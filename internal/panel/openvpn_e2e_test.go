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

// Real-daemon end-to-end for the OpenVPN device dimension (design
// openvpn-devices batch 1 completion bar): one user, two device
// certificates (default + one named device with a pinned static
// IP), both connected to the same inbound at the same time through
// the real openvpn 2.6.22 binary and the real adapter — then a
// per-device-CN kill must drop only that device.
//
// The test is opt-in: it needs a real openvpn binary, root and a
// usable /dev/net/tun, none of which CI guarantees. Set
// POLARIS_OVPN_E2E_BIN to the openvpn binary path to run it; it
// skips (never fakes) otherwise.
//
// Verified 2026-12-16 with the self-built OpenVPN 2.6.22 binary in
// a sandbox whose outer namespace lacks CAP_NET_ADMIN and filters
// outbound UDP: run inside a user+net namespace
// (unshare -rn, ip link set lo up first) so TUNSETIFF is permitted,
// and the fixture inbound runs over TCP because UDP sends are
// dropped by the sandbox filter even on loopback. All assertions
// passed there: both devices online at once, virtual IPs exactly
// the pinned .2 (default) and .3 (device), and the per-CN kill
// dropping only the device session.
func TestOVPNDevicesRealDaemonE2E(t *testing.T) {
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

	// Real tls-crypt-v2 server key + static IPs on the fixture
	// inbound, and the node pointing at loopback for the profiles.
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
	m.Protocol.OVPNStaticIP = true
	inb.Protocol = store.NewJSON(m.Protocol)
	// TCP transport: this sandbox's filter drops outbound UDP
	// even on loopback (clients die with "write UDPv4: Operation
	// not permitted" before any handshake), while TCP loopback
	// passes. The device semantics under test are
	// transport-independent.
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

	defCert, err := s.issueOVPNCert(alice)
	if err != nil {
		t.Fatal(err)
	}
	devCert, err := s.issueOVPNDeviceCert(alice, "e2e-phone")
	if err != nil {
		t.Fatal(err)
	}
	devCN := "alice-vpn~" + devCert.DeviceID

	spec, err := s.BuildSpec("n1")
	if err != nil {
		t.Fatal(err)
	}
	var specIn *model.Inbound
	for i := range spec.Inbounds {
		if spec.Inbounds[i].ID == "o1" {
			specIn = &spec.Inbounds[i]
		}
	}
	if specIn == nil || len(specIn.Users) != 2 {
		t.Fatalf("spec inbound = %+v, want 2 device entries", specIn)
	}
	pinned := map[string]string{}
	for _, u := range specIn.Users {
		pinned[u.VPNUsername] = u.VPNStaticIP
	}
	if pinned["alice-vpn"] == "" || pinned[devCN] == "" || pinned["alice-vpn"] == pinned[devCN] {
		t.Fatalf("pinned IPs = %v, want two distinct", pinned)
	}

	ctx := context.Background()
	work := t.TempDir()
	adapter := ovpnadapter.New(core.Options{WorkDir: work, BinPath: bin, Version: "2.6.22", Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	if _, err := adapter.Render(spec); err != nil {
		t.Fatal(err)
	}
	// Start the daemon from the adapter-rendered config directly
	// (instead of adapter.Start) so this test owns the process and
	// its log, and the management socket stays free for the
	// adapter's dial-per-poll path (statusFor / killFor fall back
	// to dialling when no feed session is held). The rendered
	// config, ccd files and CN map under test are the adapter's.
	instDir := filepath.Join(work, "ovpn-ovpn-jp")
	daemonLog, err := os.Create(filepath.Join(work, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer daemonLog.Close()
	daemon := exec.Command(bin, "--config", filepath.Join(instDir, "server.conf"))
	daemon.Stdout, daemon.Stderr = daemonLog, daemonLog
	if err := daemon.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = daemon.Process.Kill()
		_, _ = daemon.Process.Wait()
	})
	deadline := time.Now().Add(20 * time.Second)
	for {
		if st, err := os.Stat(filepath.Join(instDir, "mgmt.sock")); err == nil && st.Mode()&os.ModeSocket != 0 {
			break
		}
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(filepath.Join(work, "daemon.log"))
			t.Fatalf("daemon management socket never appeared; daemon log:\n%s", raw)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Both device profiles as real openvpn clients.
	startClient := func(name string, cert *store.UserOVPNCert) *exec.Cmd {
		profile, err := s.assembleOVPN(alice, &inb, &node, cert)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(work, name+".ovpn")
		if err := os.WriteFile(path, []byte(profile), 0o600); err != nil {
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
	defCmd := startClient("default", defCert)
	devCmd := startClient("device", devCert)

	sessions := func() map[string]model.OVPNSession {
		out := map[string]model.OVPNSession{}
		rows, err := adapter.OnlineSessions(ctx)
		if err != nil {
			return out
		}
		for _, r := range rows {
			if r.InboundID == "o1" {
				out[r.CN] = r
			}
		}
		return out
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(45 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		dump := func(name string) string {
			raw, _ := os.ReadFile(filepath.Join(work, name))
			return string(raw)
		}
		t.Fatalf("timed out waiting for %s; sessions=%v\n--- daemon log:\n%s\n--- default client log:\n%s\n--- device client log:\n%s",
			what, sessions(), dump("daemon.log"), dump("default.log"), dump("device.log"))
	}

	// Both devices online simultaneously, distinct virtual IPs,
	// each exactly its pinned static address.
	waitFor("both devices online", func() bool {
		got := sessions()
		_, a := got["alice-vpn"]
		_, b := got[devCN]
		return a && b
	})
	got := sessions()
	if got["alice-vpn"].VirtualIP != pinned["alice-vpn"] {
		t.Fatalf("default virtual IP = %q, want pinned %q", got["alice-vpn"].VirtualIP, pinned["alice-vpn"])
	}
	if got[devCN].VirtualIP != pinned[devCN] {
		t.Fatalf("device virtual IP = %q, want pinned %q", got[devCN].VirtualIP, pinned[devCN])
	}
	if got["alice-vpn"].UserID != aliceID || got[devCN].UserID != aliceID {
		t.Fatalf("session user attribution = %+v, want both booked to %s", got, aliceID)
	}
	if defCmd.ProcessState != nil || devCmd.ProcessState != nil {
		t.Fatal("a client process exited while both should be connected")
	}

	// Kill only the device CN: it disappears, the default device
	// stays connected.
	if err := adapter.KillOVPNSession(ctx, "o1", devCN); err != nil {
		t.Fatal(err)
	}
	waitFor("device session killed, default untouched", func() bool {
		got := sessions()
		_, devGone := got[devCN]
		_, defAlive := got["alice-vpn"]
		return !devGone && defAlive
	})
}
