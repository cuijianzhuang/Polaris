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
	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

// Real-daemon end-to-end for OpenVPN TOTP (ovpn-totp): a
// certpass + TOTP-required inbound served by the real openvpn
// 2.6.22 binary and the real adapter, with the rendered auth.sh
// execing a real polaris-agent build's ovpn-auth helper. Three
// clients tell the whole story:
//
//   - alice (bound) with "password + current code" connects;
//   - alice with a wrong code is refused (AUTH_FAILED, no session);
//   - bob (served, but never bound) is refused even though his
//     password is right.
//
// Opt-in exactly like the device e2e: POLARIS_OVPN_E2E_BIN must
// point at the real binary, and the run needs root + tun (use
// unshare -rn with lo up, as in openvpn_e2e_test.go).
func TestOVPNTOTPRealDaemonE2E(t *testing.T) {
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

	// The verify helper the rendered auth.sh will exec: a real
	// polaris-agent build, so the subcommand wiring in cmd/agent is
	// exercised, not a test double.
	repoRoot := filepath.Join("..", "..")
	agentBin := filepath.Join(t.TempDir(), "polaris-agent")
	if out, err := exec.Command("go", "build", "-o", agentBin, "./cmd/agent").CombinedOutput(); err != nil {
		// Run from the repo root so the package path resolves.
		cmd := exec.Command("go", "build", "-o", agentBin, "./cmd/agent")
		cmd.Dir = repoRoot
		if out2, err2 := cmd.CombinedOutput(); err2 != nil {
			t.Fatalf("build polaris-agent helper: %v\n%s\n%s", err2, out, out2)
		}
	}

	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)

	// Bob: complete VPN credentials + certificate, but no TOTP.
	_, bobOut := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bobOut["id"].(string)
	if code, out := c.do("PUT", "/users/"+bobID, map[string]any{
		"username": "bob", "vpnUsername": "bob-vpn", "vpnPassword": "hunter-2",
	}); code != 200 {
		t.Fatalf("set bob VPN credentials: %d %v", code, out)
	}
	bob := ovpnUser(t, s, bobID)

	// Alice binds TOTP (store layer; the portal flow itself is
	// covered by TestVPNTOTPBindFlow).
	secret, err := vpntotp.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", aliceID).Updates(map[string]any{
		"vpn_totp_secret_enc": s.st.Box.Seal(secret), "vpn_totp_enabled": true,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// Inbound: certpass + TOTP required, real tls-crypt key, TCP on
	// loopback (this sandbox drops outbound UDP; see the device e2e).
	serverKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}
	var inb store.Inbound
	if err := s.st.DB.First(&inb, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&inb)
	m.Protocol.OVPNMode = "certpass"
	m.Protocol.OVPNTOTPRequired = true
	m.Protocol.OVPNTLSServerKey = s.st.Box.Seal(string(serverKey))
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

	aliceCert, err := s.issueOVPNCert(alice)
	if err != nil {
		t.Fatal(err)
	}
	bobCert, err := s.issueOVPNCert(bob)
	if err != nil {
		t.Fatal(err)
	}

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
		t.Fatalf("spec inbound users = %+v, want alice + bob", specIn)
	}
	seeds := map[string]string{}
	for _, u := range specIn.Users {
		seeds[u.VPNUsername] = u.VPNTOTPSecret
	}
	if seeds["alice-vpn"] != secret || seeds["bob-vpn"] != "" {
		t.Fatalf("spec seeds = %v, want alice's seed and bob empty", seeds)
	}

	ctx := context.Background()
	work := t.TempDir()
	adapter := ovpnadapter.New(core.Options{WorkDir: work, BinPath: bin, Version: "2.6.22",
		HelperPath: agentBin, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	if _, err := adapter.Render(spec); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(work, "ovpn-ovpn-jp")
	usersTxt, err := os.ReadFile(filepath.Join(instDir, "users.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(usersTxt), "alice-vpn\tsecret-1\t"+secret) ||
		!strings.Contains(string(usersTxt), "bob-vpn\thunter-2\t-") {
		t.Fatalf("users.txt =\n%s", usersTxt)
	}
	authSh, err := os.ReadFile(filepath.Join(instDir, "auth.sh"))
	if err != nil || !strings.Contains(string(authSh), "ovpn-auth") {
		t.Fatalf("auth.sh = %q, %v", authSh, err)
	}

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

	sessions := func() map[string]bool {
		out := map[string]bool{}
		rows, err := adapter.OnlineSessions(ctx)
		if err != nil {
			return out
		}
		for _, r := range rows {
			if r.InboundID == "o1" {
				out[r.CN] = true
			}
		}
		return out
	}

	// runClient starts one real openvpn client with the given
	// password-field content and returns its log path. The profile's
	// bare auth-user-pass is overridden by the appended directive
	// pointing at the credentials file.
	runClient := func(name string, u *store.User, cert *store.UserOVPNCert, passwordField string) string {
		t.Helper()
		profile, err := s.assembleOVPN(u, &inb, &node, cert)
		if err != nil {
			t.Fatal(err)
		}
		credPath := filepath.Join(work, name+".cred")
		cn := u.VPNUsername
		if err := os.WriteFile(credPath, []byte(cn+"\n"+passwordField+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		profile += "auth-user-pass " + credPath + "\n"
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
		return filepath.Join(work, name+".log")
	}
	logText := func(path string) string {
		raw, _ := os.ReadFile(path)
		return string(raw)
	}

	// Case 1: bound user, password + current code → session online.
	code, err := vpntotp.Code(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	goodLog := runClient("good", alice, aliceCert, "secret-1"+code)
	deadline = time.Now().Add(45 * time.Second)
	for !sessions()["alice-vpn"] {
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(filepath.Join(work, "daemon.log"))
			t.Fatalf("bound user never came online\n--- daemon log:\n%s\n--- client log:\n%s", raw, logText(goodLog))
		}
		time.Sleep(500 * time.Millisecond)
	}

	// Case 2: bound user, wrong code → refused, no session.
	wrong := "000000"
	if c, _ := vpntotp.Code(secret, time.Now()); c == wrong {
		wrong = "111111"
	}
	badLog := runClient("badcode", alice, aliceCert, "secret-1"+wrong)
	// Case 3: unbound user, correct password (+ a code-shaped tail)
	// → refused, no session.
	bobLog := runClient("unbound", bob, bobCert, "hunter-2"+wrong)

	// Both refusals must surface as AUTH_FAILED in the client logs
	// and neither may hold a session. Bob's CN must never appear;
	// alice's only session is case 1's.
	deadline = time.Now().Add(45 * time.Second)
	for {
		bad, bobL := logText(badLog), logText(bobLog)
		if strings.Contains(bad, "AUTH_FAILED") && strings.Contains(bobL, "AUTH_FAILED") {
			break
		}
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(filepath.Join(work, "daemon.log"))
			t.Fatalf("refusals never surfaced\n--- daemon log:\n%s\n--- bad-code client log:\n%s\n--- unbound client log:\n%s", raw, bad, bobL)
		}
		time.Sleep(500 * time.Millisecond)
	}
	got := sessions()
	if got["bob-vpn"] {
		t.Fatal("unbound user holds a session")
	}
	if !got["alice-vpn"] {
		t.Fatal("the good session should still be online")
	}
	// Exactly one alice session: the bad-code attempt added none.
	rows, err := adapter.OnlineSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.InboundID == "o1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("sessions = %d, want exactly the one good connection", n)
	}
}
