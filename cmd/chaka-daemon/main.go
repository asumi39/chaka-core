// chaka-daemon hosts chaka-core for macOS, Linux, and Windows native UI clients.
// With --kernel-helper, it runs strictly as the minimal privileged TUN kernel RPC daemon.
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/asumi39/chaka-core/diaglog"
	"github.com/asumi39/chaka-core/engine"
	"github.com/asumi39/chaka-core/ipc"
	"github.com/asumi39/chaka-core/kernelrpc"
	"github.com/asumi39/chaka-core/sysproxy"
)

type kernelLogSinkAdapter struct {
	store *diaglog.Store
}

func (a kernelLogSinkAdapter) Tail(afterSeq uint64, limit int) ([]kernelrpc.LogEntry, uint64, string) {
	entries, nextSeq, _ := a.store.Tail(afterSeq, limit, "", "")
	out := make([]kernelrpc.LogEntry, len(entries))
	for i, e := range entries {
		out[i] = kernelrpc.LogEntry{
			Seq:     e.Seq,
			Time:    e.Time,
			Level:   e.Level,
			Source:  e.Source,
			Message: e.Message,
		}
	}
	return out, nextSeq, a.store.Level()
}

func (a kernelLogSinkAdapter) SetLevel(level string) (string, error) {
	return a.store.SetLevel(level)
}

func (a kernelLogSinkAdapter) Append(level, source, msg string) {
	a.store.Append(level, source, msg)
}

func main() {
	socketPath := flag.String("socket", "", "IPC endpoint path (Unix socket or Windows Named Pipe)")
	socketUID := flag.Int("socket-uid", -1, "Optional UID to own the Unix socket (for root LaunchDaemon mode)")
	dataDir := flag.String("data-dir", "", "Directory storing account metadata, mihomo cache, and isolated tsnet states")
	controllerAddr := flag.String("controller", "127.0.0.1:19090", "mihomo external-controller listen address")
	useStub := flag.Bool("stub", false, "Run with in-memory stub kernel (for UI/IPC dev without network changes)")
	noSysProxy := flag.Bool("no-sysproxy", false, "Disable automatic OS system proxy updates")
	kernelHelper := flag.Bool("kernel-helper", false, "Run strictly as the privileged TUN kernel RPC helper")
	kernelHelperSocket := flag.String("kernel-helper-socket", "", "IPC endpoint of the decoupled privileged kernel helper")
	legacySocket := flag.String("legacy-socket", "", "Optional legacy monolithic daemon endpoint for migration detection")
	parentPID := flag.Int("parent-pid", 0, "Optional parent UI PID; exits cleanly when the parent process terminates")
	flag.Parse()

	defData, defSock := defaultPaths(*kernelHelper)
	if *dataDir == "" {
		*dataDir = defData
	}
	if *socketPath == "" {
		*socketPath = defSock
	}

	if *kernelHelper {
		helperLogStore := diaglog.NewStore(diaglog.DefaultDesktopCapacity, diaglog.LevelInfo)
		log.SetOutput(io.MultiWriter(os.Stderr, helperLogStore.StdLogWriter("helper")))
		stopBridge := engine.StartMihomoLogBridge(helperLogStore)
		defer stopBridge()

		runHelper := func(ctx context.Context) error {
			mk, err := engine.NewMihomoKernel(*dataDir)
			if err != nil {
				return err
			}
			ksrv := kernelrpc.NewServer(mk, engine.MihomoVersion, engine.CoreVersion, *dataDir, *socketUID)
			ksrv.SetLogSink(kernelLogSinkAdapter{store: helperLogStore})
			log.Printf("chaka-kernel-helper %s (kernelrpc %s, mihomo=%s, privileged=%v) listening on %s",
				engine.CoreVersion, kernelrpc.ProtocolVersion, engine.MihomoVersion, kernelrpc.IsPrivileged(), *socketPath)
			err = ksrv.ListenUnixWithOwner(ctx, *socketPath, *socketUID)
			log.Printf("chaka-kernel-helper shutdown complete")
			return err
		}

		if handled, err := runMaybeWindowsService("ChakaKernelHelper", runHelper); handled {
			if err != nil {
				log.Fatalf("chaka-kernel-helper service error: %v", err)
			}
			return
		}

		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runHelper(ctx); err != nil {
			log.Fatalf("chaka-kernel-helper server error: %v", err)
		}
		return
	}

	logStore := diaglog.NewStore(diaglog.DefaultDesktopCapacity, diaglog.LevelInfo)
	log.SetOutput(io.MultiWriter(os.Stderr, logStore.StdLogWriter("core")))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var kernel engine.Kernel
	var sp sysproxy.Manager = sysproxy.NoopManager{}
	if *useStub {
		kernel = engine.NewStubKernel()
	} else {
		// Use dataDir as mihomo home so isolated tailnets/<id> state-dirs satisfy mihomo's subpath check.
		mk, err := engine.NewMihomoKernel(*dataDir)
		if err != nil {
			log.Fatalf("chaka-daemon mihomo init failed: %v", err)
		}
		if *kernelHelperSocket != "" {
			hk := engine.NewHybridKernel(mk, *kernelHelperSocket, *legacySocket, kernelrpc.ExecutableSHA256())
			hk.SetDataDir(*dataDir)
			kernel = hk
		} else {
			kernel = mk
		}
		if !*noSysProxy {
			sp = sysproxy.NewPlatformManager()
		}
	}

	ctrl, err := engine.NewController(engine.Options{
		DataDir:        *dataDir,
		OwnerUID:       *socketUID,
		Kernel:         kernel,
		SysProxy:       sp,
		ControllerAddr: *controllerAddr,
		LogStore:       logStore,
	})
	if err != nil {
		log.Fatalf("chaka-daemon init failed: %v", err)
	}
	defer ctrl.Close()

	bgCtx, bgCancel := context.WithCancel(ctx)
	defer bgCancel()
	ctrl.StartBackground(bgCtx)

	if *parentPID > 0 {
		pid := *parentPID
		go kernelrpc.WatchProcessExit(ctx, pid, func() {
			log.Printf("chaka-daemon: parent process %d exited; shutting down cleanly", pid)
			bgCancel()
			stop()
		})
	}

	srv := ipc.NewServer(ctrl)
	srv.SetOnBeforeShutdown(bgCancel)
	srv.SetOnShutdown(stop)
	log.Printf("chaka-daemon %s (protocol %s, kernel=%s) listening on %s",
		engine.CoreVersion, ctrl.Version().ProtocolVersion, ctrl.Version().KernelMode, *socketPath)
	err = srv.ListenUnixWithOwner(ctx, *socketPath, *socketUID)
	// Clean shutdown: stop background loops first, disconnect kernel, close connections, restore proxy.
	bgCancel()
	stop()
	ctrl.Disconnect()
	log.Printf("chaka-daemon shutdown complete")
	if err != nil {
		log.Fatalf("chaka-daemon server error: %v", err)
	}
}
