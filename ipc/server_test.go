package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/asumi39/chaka-core/engine"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
	"github.com/asumi39/chaka-core/tailscale"
)

func sendRPC(t *testing.T, conn net.Conn, id, method string, params any) v1.Response {
	t.Helper()
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			t.Fatalf("marshal params: %v", err)
		}
		rawParams = b
	}
	reqBytes, err := json.Marshal(v1.Request{
		ID:      id,
		Version: v1.Version,
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if _, err := conn.Write(append(reqBytes, '\n')); err != nil {
		t.Fatalf("write request: %v", err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var resp v1.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp
}

func TestUnixSocketRoundTrip(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "chaka.sock")
	ctrl, err := engine.NewController(engine.Options{
		DataDir: dir,
		Kernel:  engine.NewStubKernel(),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := NewServer(ctrl)
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnix(ctx, sock)
	}()

	var conn net.Conn
	for i := 0; i < 40; i++ {
		conn, err = net.Dial("unix", sock)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial unix socket failed: %v", err)
	}
	defer conn.Close()

	// core.version
	vResp := sendRPC(t, conn, "1", "core.version", nil)
	if vResp.Error != nil {
		t.Fatalf("core.version error: %+v", vResp.Error)
	}

	// state.get
	sResp := sendRPC(t, conn, "2", "state.get", nil)
	if sResp.Error != nil {
		t.Fatalf("state.get error: %+v", sResp.Error)
	}

	// tailnet.addEmbedded -> tailnet.switch -> tailnet.disconnect
	addResp := sendRPC(t, conn, "3", "tailnet.addEmbedded", v1.AddEmbeddedTailnetParams{
		Name:         "Home",
		Hostname:     "chaka-mac",
		AcceptRoutes: true,
	})
	if addResp.Error != nil {
		t.Fatalf("tailnet.addEmbedded error: %+v", addResp.Error)
	}
	rawProf, _ := json.Marshal(addResp.Result)
	var prof v1.TailnetProfile
	_ = json.Unmarshal(rawProf, &prof)
	if prof.ID == "" || prof.Name != "Home" {
		t.Fatalf("unexpected profile: %+v", prof)
	}

	swResp := sendRPC(t, conn, "4", "tailnet.switch", v1.TailnetIDParams{ID: prof.ID})
	if swResp.Error != nil {
		t.Fatalf("tailnet.switch error: %+v", swResp.Error)
	}
	rawSnap, _ := json.Marshal(swResp.Result)
	var snap v1.StateSnapshot
	_ = json.Unmarshal(rawSnap, &snap)
	if snap.ActiveTailnetID != prof.ID {
		t.Fatalf("expected activeTailnetId=%q, got %q", prof.ID, snap.ActiveTailnetID)
	}

	dcResp := sendRPC(t, conn, "5", "tailnet.disconnect", nil)
	if dcResp.Error != nil {
		t.Fatalf("tailnet.disconnect error: %+v", dcResp.Error)
	}
	rawSnap2, _ := json.Marshal(dcResp.Result)
	var snap2 v1.StateSnapshot
	_ = json.Unmarshal(rawSnap2, &snap2)
	if snap2.ActiveTailnetID != "" {
		t.Fatalf("expected cleared activeTailnetId, got %q", snap2.ActiveTailnetID)
	}

	cancel()
	<-done
}

type mockIPCLoginDriver struct {
	authURL string
}

func (d mockIPCLoginDriver) RunInteractiveLogin(ctx context.Context, _ tailscale.LoginRequest, cb tailscale.LoginCallbacks) (tailscale.LoginResult, error) {
	if cb.OnAuthURL != nil {
		cb.OnAuthURL(d.authURL)
	}
	<-ctx.Done()
	return tailscale.LoginResult{}, ctx.Err()
}

func TestTailnetOAuthRPCRoundTrip(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "chaka.sock")
	ctrl, err := engine.NewController(engine.Options{
		DataDir: dir,
		Kernel:  engine.NewStubKernel(),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	ctrl.SetTailnetLoginDriver(mockIPCLoginDriver{authURL: "https://login.tailscale.com/a/ipc456"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := NewServer(ctrl)
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnix(ctx, sock)
	}()

	var conn net.Conn
	for i := 0; i < 40; i++ {
		conn, err = net.Dial("unix", sock)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial unix socket failed: %v", err)
	}
	defer conn.Close()

	startResp := sendRPC(t, conn, "1", "tailnet.startLogin", v1.StartTailnetLoginParams{AcceptRoutes: true})
	if startResp.Error != nil {
		t.Fatalf("tailnet.startLogin error: %+v", startResp.Error)
	}
	rawProf, _ := json.Marshal(startResp.Result)
	var prof v1.TailnetProfile
	_ = json.Unmarshal(rawProf, &prof)
	if prof.ID == "" || prof.AuthURL != "https://login.tailscale.com/a/ipc456" || prof.Status != "needs_auth" {
		t.Fatalf("unexpected startLogin profile: %+v", prof)
	}

	cancelResp := sendRPC(t, conn, "2", "tailnet.cancelLogin", v1.TailnetIDParams{ID: prof.ID})
	if cancelResp.Error != nil {
		t.Fatalf("tailnet.cancelLogin error: %+v", cancelResp.Error)
	}
	rawSnap, _ := json.Marshal(cancelResp.Result)
	var snap v1.StateSnapshot
	_ = json.Unmarshal(rawSnap, &snap)
	if len(snap.Tailnets) != 0 {
		t.Fatalf("expected canceled tailnet removed, got %+v", snap.Tailnets)
	}

	cancel()
	<-done
}

func TestUpdateRPCsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "chaka.sock")
	ctrl, err := engine.NewController(engine.Options{
		DataDir: dir,
		Kernel:  engine.NewStubKernel(),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := NewServer(ctrl)
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnix(ctx, sock)
	}()

	var conn net.Conn
	for i := 0; i < 40; i++ {
		conn, err = net.Dial("unix", sock)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial unix socket failed: %v", err)
	}
	defer conn.Close()

	auto := false
	okResp := sendRPC(t, conn, "1", "update.setConfig", v1.SetUpdateConfigParams{AutoCheck: &auto})
	if okResp.Error != nil {
		t.Fatalf("update.setConfig failed: %+v", okResp.Error)
	}
	chkResp := sendRPC(t, conn, "2", "update.check", v1.CheckUpdateParams{CurrentVersion: "0.2.0", Force: true})
	if chkResp.Error != nil {
		t.Fatalf("update.check failed: %+v", chkResp.Error)
	}
	rawInfo, _ := json.Marshal(chkResp.Result)
	var info v1.UpdateInfo
	_ = json.Unmarshal(rawInfo, &info)
	if info.Status != v1.UpdateUnconfigured || info.Source != "none" || info.AutoCheck {
		t.Fatalf("unexpected update.check result: %+v", info)
	}

	cancel()
	<-done
}

func TestLogsRPCsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "chaka.sock")
	ctrl, err := engine.NewController(engine.Options{
		DataDir: dir,
		Kernel:  engine.NewStubKernel(),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	defer ctrl.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := NewServer(ctrl)
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnix(ctx, sock)
	}()

	var conn net.Conn
	for i := 0; i < 40; i++ {
		conn, err = net.Dial("unix", sock)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial unix socket failed: %v", err)
	}
	defer conn.Close()

	tailResp := sendRPC(t, conn, "1", "logs.tail", v1.LogsTailParams{Limit: 50})
	if tailResp.Error != nil {
		t.Fatalf("logs.tail failed: %+v", tailResp.Error)
	}
	rawRes, _ := json.Marshal(tailResp.Result)
	var res v1.LogsResult
	if err := json.Unmarshal(rawRes, &res); err != nil {
		t.Fatalf("decode LogsResult: %v", err)
	}
	if len(res.Entries) == 0 || res.Stats == nil || res.Stats.CoreVersion != engine.CoreVersion {
		t.Fatalf("unexpected logs.tail result: %+v", res)
	}

	lvlResp := sendRPC(t, conn, "2", "logs.setLevel", v1.LogsSetLevelParams{Level: "debug"})
	if lvlResp.Error != nil {
		t.Fatalf("logs.setLevel failed: %+v", lvlResp.Error)
	}

	clrResp := sendRPC(t, conn, "3", "logs.clear", nil)
	if clrResp.Error != nil {
		t.Fatalf("logs.clear failed: %+v", clrResp.Error)
	}

	afterResp := sendRPC(t, conn, "4", "logs.tail", v1.LogsTailParams{Limit: 50})
	if afterResp.Error != nil {
		t.Fatalf("post-clear logs.tail failed: %+v", afterResp.Error)
	}
	rawAfter, _ := json.Marshal(afterResp.Result)
	var after v1.LogsResult
	_ = json.Unmarshal(rawAfter, &after)
	if len(after.Entries) != 0 || after.LogLevel != "debug" {
		t.Fatalf("expected cleared entries and debug level, got %+v", after)
	}

	cancel()
	<-done
}
