package panel

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	ovpnadapter "github.com/cuijianzhuang/polaris/internal/core/openvpn"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Real-daemon smoke for the OpenVPN event history: the real
// openvpn 2.6.22 binary, the real adapter (daemon started through
// adapter.Start, so the metering feed holds the one management
// connection) and real clients — one wrong-password attempt, one
// good connection, one panel-initiated kill. All three event kinds
// must be drained by the adapter, and status / kill must keep
// working on the feed's connection while events flow (the #653
// single-connection discipline).
//
// Opt-in like the device e2e: POLARIS_OVPN_E2E_BIN points at the
// openvpn binary; needs root + /dev/net/tun. Run inside a user+net
// namespace (unshare -rn, lo up) in this sandbox; the fixture
// inbound runs over TCP because the sandbox filter drops outbound
// UDP even on loopback.
//
// Verified 2026-12-17 with the self-built OpenVPN 2.6.22 binary:
// auth_failed (127.0.0.1) for the wrong password, connect on the
// good login, disconnect with byte totals after the kill, and
// OnlineSessions answering throughout.
func TestOVPNEventsRealDaemonE2E(t *testing.T) {
	bin := os.Getenv("POLARIS_OVPN_E2E_BIN")
	if bin == "" {
		t.Skip("POLARIS_OVPN_E2E_BIN not set: real-daemon e2e not run")
	}
	if out, err := exec.Command(bin, "--version").CombinedOutput(); err != nil ||
		!strings.Contains(string(out), "OpenVPN 2.6") {
		t.Skipf("binary at %q is not a runnable OpenVPN 2.6: %v %s", bin, err, out)
	}
	if os.Geteuid() != 0 {
		t.Skip("real-daemon e2e needs root (tun device)")
	}

	s, _, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)

	serverKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}
	var inb store.Inbound
	if err := s.st.DB.First(&inb, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&inb)
	m.Protocol.OVPNTLSServerKey = s.st.Box.Seal(string(serverKey))
	m.Protocol.OVPNMode = "certpass" // alice's fixture password is secret-1
	inb.Protocol = store.NewJSON(m.Protocol)
	inb.Transport = store.NewJSON(model.TransportSpec{Type: model.TransTCP})
	if err := s.st.DB.Save(&inb).Error; err != nil {
		t.Fatal(err)
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", "n1").Error; err != nil {
		t.Fatal(err)
	}
	node.Domain = "127.0.0.1"
	if err := s.st.DB.Save(&node).Error; err != nil {
		t.Fatal(err)
	}
	cert, err := s.issueOVPNCert(alice)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := s.BuildSpec("n1")
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	work := t.TempDir()
	adapter := ovpnadapter.New(core.Options{WorkDir: work, BinPath: bin, Version: "2.6.22", Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	if _, err := adapter.Render(spec); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("adapter start: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Stop(ctx) })

	profile, err := s.assembleOVPN(alice, &inb, &node, cert)
	if err != nil {
		t.Fatal(err)
	}
	startClient := func(name, password string) *exec.Cmd {
		passPath := filepath.Join(work, name+".pass")
		if err := os.WriteFile(passPath, []byte("alice-vpn\n"+password+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		p := strings.Replace(profile, "auth-user-pass\n", "auth-user-pass "+passPath+"\n", 1)
		if p == profile {
			t.Fatal("profile has no auth-user-pass line to point at the password file")
		}
		path := filepath.Join(work, name+".ovpn")
		if err := os.WriteFile(path, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
		logFile, err := os.Create(filepath.Join(work, name+".log"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, "--config", path)
		cmd.Stdout, cmd.Stderr = logFile, logFile
		if err := cmd.Start(); err != nil {
			t.Fatalf("start client %s: %v", name, err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
			logFile.Close()
		})
		return cmd
	}

	// Drain continuously: events are asserted as a stream, in
	// arrival order.
	var got []model.OVPNEvent
	drain := func() { got = append(got, adapter.DrainOVPNEvents()...) }
	waitEvent := func(what string, pred func(model.OVPNEvent) bool) model.OVPNEvent {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			drain()
			for _, ev := range got {
				if pred(ev) {
					return ev
				}
			}
			time.Sleep(300 * time.Millisecond)
		}
		raw, _ := os.ReadFile(filepath.Join(work, "bad.log"))
		raw2, _ := os.ReadFile(filepath.Join(work, "good.log"))
		t.Fatalf("timed out waiting for %s; events=%+v\n--- bad client log:\n%s\n--- good client log:\n%s", what, got, raw, raw2)
		return model.OVPNEvent{}
	}

	// 1) Wrong password: the client is rejected, and the ONLY trace
	// on the node is the auth hook's failure line — the event must
	// still arrive, with the attempted CN and the source IP.
	bad := startClient("bad", "wrong-pass")
	_ = bad.Wait() // the daemon rejects it; the client exits or gives up
	ev := waitEvent("auth_failed", func(ev model.OVPNEvent) bool {
		return ev.Kind == model.OVPNEventAuthFailed && ev.CN == "alice-vpn"
	})
	if ev.RemoteIP != "127.0.0.1" || ev.UserID != aliceID || ev.InboundID != "o1" {
		t.Fatalf("auth_failed event = %+v", ev)
	}

	// 2) Correct password: connect event, and the session plane
	// (status + kill) still works on the feed's one connection.
	good := startClient("good", "secret-1")
	ev = waitEvent("connect", func(ev model.OVPNEvent) bool {
		return ev.Kind == model.OVPNEventConnect && ev.CN == "alice-vpn"
	})
	if ev.RemoteIP != "127.0.0.1" || ev.VirtualIP == "" || ev.UserID != aliceID {
		t.Fatalf("connect event = %+v", ev)
	}
	sessions, err := adapter.OnlineSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].CN != "alice-vpn" {
		t.Fatalf("OnlineSessions while feed holds the socket = %+v, %v", sessions, err)
	}
	if err := adapter.KillOVPNSession(ctx, "o1", "alice-vpn"); err != nil {
		t.Fatalf("kill: %v", err)
	}
	ev = waitEvent("disconnect", func(ev model.OVPNEvent) bool {
		return ev.Kind == model.OVPNEventDisconnect && ev.CN == "alice-vpn"
	})
	// The disconnect event comes from the daemon's
	// client-disconnect hook: it carries the session's final byte
	// counters, not a poll's last sample.
	if ev.VirtualIP == "" || ev.BytesIn+ev.BytesOut == 0 {
		t.Fatalf("disconnect event = %+v, want virtual IP and final byte totals", ev)
	}
	// The good client auto-reconnects after the kill (its profile
	// retries forever), so there is nothing to Wait for — cleanup
	// kills the process.
	_ = good
}
