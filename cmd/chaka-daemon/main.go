// chaka-daemon hosts chaka-core for macOS, Linux, and Windows native UI clients.
// With --kernel-helper, it runs strictly as the minimal privileged TUN kernel RPC daemon.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/asumi39/chaka-core/engine"
	"github.com/asumi39/chaka-core/ipc"
	"github.com/asumi39/chaka-core/kernelrpc"
	"github.com/asumi39/chaka-core/sysproxy"
)

func main() {
	home, _ := os.UserHomeDir()
	defaultData := filepath.Join(home, ".local", "share", "chaka")
	defaultSock := filepath.Join(os.TempDir(), "chaka.sock")

	socketPath := flag.String("socket", defaultSock, "Unix domain socket path for JSON-RPC v1 IPC")
	socketUID := flag.Int("socket-uid", -1, "Optional UID to own the Unix socket (for root LaunchDaemon mode)")
	dataDir := flag.String("data-dir", defaultData, "Directory storing account metadata, mihomo cache, and isolated tsnet states")
	controllerAddr := flag.String("controller", "127.0.0.1:19090", "mihomo external-controller listen address")
	useStub := flag.Bool("stub", false, "Run with in-memory stub kernel (for UI/IPC dev without network changes)")
	noSysProxy := flag.Bool("no-sysproxy", false, "Disable automatic OS system proxy updates")
	kernelHelper := flag.Bool("kernel-helper", false, "Run strictly as the privileged TUN kernel RPC helper")
	kernelHelperSocket := flag.String("kernel-helper-socket", "", "Unix socket path of the decoupled privileged kernel helper")
	legacySocket := flag.String("legacy-socket", "", "Optional legacy monolithic daemon socket path for migration detection")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *kernelHelper {
		mk, err := engine.NewMihomoKernel(*dataDir)
		if err != nil {
			log.Fatalf("chaka-kernel-helper mihomo init failed: %v", err)
		}
		ksrv := kernelrpc.NewServer(mk, engine.MihomoVersion, engine.CoreVersion, *dataDir, *socketUID)
		log.Printf("chaka-kernel-helper %s (kernelrpc %s, mihomo=%s, privileged=%v) listening on %s",
			engine.CoreVersion, kernelrpc.ProtocolVersion, engine.MihomoVersion, os.Geteuid() == 0, *socketPath)
		err = ksrv.ListenUnixWithOwner(ctx, *socketPath, *socketUID)
		log.Printf("chaka-kernel-helper shutdown complete")
		if err != nil {
			log.Fatalf("chaka-kernel-helper server error: %v", err)
		}
		return
	}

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
			kernel = engine.NewHybridKernel(mk, *kernelHelperSocket, *legacySocket, kernelrpc.ExecutableSHA256())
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
	})
	if err != nil {
		log.Fatalf("chaka-daemon init failed: %v", err)
	}

	ctrl.StartBackground(ctx)

	srv := ipc.NewServer(ctrl)
	srv.SetOnShutdown(stop)
	log.Printf("chaka-daemon %s (protocol %s, kernel=%s) listening on %s",
		engine.CoreVersion, ctrl.Version().ProtocolVersion, ctrl.Version().KernelMode, *socketPath)
	err = srv.ListenUnixWithOwner(ctx, *socketPath, *socketUID)
	// Clean shutdown: stop background loops first, disconnect kernel, close connections, restore proxy.
	stop()
	ctrl.Disconnect()
	log.Printf("chaka-daemon shutdown complete")
	if err != nil {
		log.Fatalf("chaka-daemon server error: %v", err)
	}
}
