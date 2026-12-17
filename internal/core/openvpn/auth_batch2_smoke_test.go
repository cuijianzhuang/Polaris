package openvpn

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

// Real-binary smoke for ovpn-auth-batch2 (per-user mode overrides,
// TOTP priority, hook-side lockout): a real openvpn 2.6.22 server
// rendered by the adapter, real clients connecting over TCP on
// loopback. Opt-in like the other smokes: POLARIS_OVPN_E2E_BIN
// points at the openvpn binary; run the test itself inside
// `unshare -rn` (with lo up) so server and clients share one
// throwaway namespace:
//
//	unshare -rn sh -c 'ip link set lo up; POLARIS_OVPN_E2E_BIN=... go test -run TestOVPNAuthBatch2RealBinarySmoke ./internal/core/openvpn/ -v -timeout 10m'
//
// The rendered auth.sh execs this test binary as the ovpn-auth
// helper (TestMain in auth_batch2_test.go dispatches it), which is
// exactly the production chain with the agent binary.
func TestOVPNAuthBatch2RealBinarySmoke(t *testing.T) {
	bin := os.Getenv("POLARIS_OVPN_E2E_BIN")
	if bin == "" {
		t.Skip("POLARIS_OVPN_E2E_BIN not set: real-binary smoke not run")
	}
	if out, err := exec.Command(bin, "--version").CombinedOutput(); err != nil ||
		!strings.Contains(string(out), "OpenVPN 2.6") {
		t.Skipf("binary at %q is not a runnable OpenVPN 2.6: %v %s", bin, err, out)
	}
	if os.Geteuid() != 0 {
		t.Skip("real-binary smoke needs root (tun device)")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ca, err := pki.NewVPNCa()
	if err != nil {
		t.Fatal(err)
	}
	serverCert, serverKeyPEM, _, err := ca.SignServerCert("server", nil, nil, 365)
	if err != nil {
		t.Fatal(err)
	}
	crlPEM, err := ca.BuildCRL(nil, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tlsServerKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}

	clientKeyFor := func(cn string) (certPEM, keyPEM, tlsClientKey []byte) {
		t.Helper()
		certPEM, keyPEM, _, err = ca.SignClientCert(cn, 365)
		if err != nil {
			t.Fatal(err)
		}
		kc, err := pki.TLSCryptClientKeyMaterial()
		if err != nil {
			t.Fatal(err)
		}
		tlsClientKey, err = pki.TLSCryptClientKey(tlsServerKey, kc)
		if err != nil {
			t.Fatal(err)
		}
		return certPEM, keyPEM, tlsClientKey
	}

	// startServer renders one inbound through the adapter and
	// launches the real daemon on 127.0.0.1:port (TCP).
	startServer := func(tag string, port int, proto model.ProtocolSpec, users []model.User) (*Adapter, string, *exec.Cmd, *os.File) {
		t.Helper()
		proto.Type = model.ProtoOpenVPN
		proto.VPNPoolV4 = "10.13.0.0/24"
		proto.OVPNTLSServerKey = string(tlsServerKey)
		proto.OVPNLocal = "127.0.0.1"
		dir := t.TempDir()
		if keep := os.Getenv("POLARIS_OVPN_SMOKE_KEEP"); keep != "" {
			dir = filepath.Join(keep, tag)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		a := New(core.Options{WorkDir: dir, HelperPath: self})
		spec := &model.NodeSpec{NodeID: "n1", Inbounds: []model.Inbound{{
			ID: "i1", Tag: tag, Core: model.CoreOpenVPN, Enabled: true, Port: port,
			Transport: model.TransportSpec{Type: model.TransTCP},
			Protocol:  proto,
			Security: model.SecuritySpec{
				CACertPEM: string(ca.CertPEM), CertPEM: string(serverCert),
				KeyPEM: string(serverKeyPEM), CRLPEM: string(crlPEM),
			},
			Users: users,
		}}}
		if _, err := a.Render(spec); err != nil {
			t.Fatal(err)
		}
		instDir := filepath.Join(dir, "ovpn-"+tag)
		logFile, err := os.Create(filepath.Join(dir, "server.log"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, "--config", filepath.Join(instDir, "server.conf"))
		cmd.Stdout, cmd.Stderr = logFile, logFile
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, logFile.Name(), "Initialization Sequence Completed", 20*time.Second)
		return a, instDir, cmd, logFile
	}

	devSeq := 0
	// tryConnect runs one real client; auth is "" (no auth-user-pass
	// line at all), or "user\npass\n" written to an auth file.
	tryConnect := func(port int, cn, auth string) bool {
		t.Helper()
		certPEM, keyPEM, tlsClientKey := clientKeyFor(cn)
		dir := t.TempDir()
		devSeq++
		var b strings.Builder
		fmt.Fprintf(&b, "client\ndev tun%d\nproto tcp-client\n", 10+devSeq)
		fmt.Fprintf(&b, "remote 127.0.0.1 %d\n", port)
		b.WriteString("resolv-retry infinite\nnobind\npersist-key\npersist-tun\nremote-cert-tls server\n")
		b.WriteString("data-ciphers AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305\nauth SHA256\nverb 3\n")
		if auth != "" {
			authFile := filepath.Join(dir, "auth.txt")
			if err := os.WriteFile(authFile, []byte(auth), 0o600); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "auth-user-pass %s\n", authFile)
		}
		fmt.Fprintf(&b, "<ca>\n%s</ca>\n<cert>\n%s</cert>\n<key>\n%s</key>\n<tls-crypt-v2>\n%s</tls-crypt-v2>\n",
			ca.CertPEM, certPEM, keyPEM, tlsClientKey)
		cfg := filepath.Join(dir, "client.ovpn")
		if err := os.WriteFile(cfg, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(dir, "client.log")
		logFile, err := os.Create(logPath)
		if err != nil {
			t.Fatal(err)
		}
		defer logFile.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--config", cfg)
		cmd.Stdout, cmd.Stderr = logFile, logFile
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			raw, _ := os.ReadFile(logPath)
			s := string(raw)
			if strings.Contains(s, "Initialization Sequence Completed") {
				return true
			}
			if strings.Contains(s, "AUTH_FAILED") || strings.Contains(s, "AUTH: Received control message: AUTH_FAILED") {
				return false
			}
			time.Sleep(200 * time.Millisecond)
		}
		raw, _ := os.ReadFile(logPath)
		t.Fatalf("client for %s neither connected nor failed in time:\n%s", cn, raw)
		return false
	}

	stopServer := func(cmd *exec.Cmd, logFile *os.File) {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = logFile.Close()
	}

	// Scenario 1: certpass inbound, certonly-override user with no
	// VPN password on file connects — the daemon requires some
	// credential block from the peer before it will run the verify
	// hook at all ("Auth Username/Password was not provided by
	// peer"), which is why the panel keeps the auth-user-pass line
	// in this user's profile; the helper must accept any password
	// content for the certonly row (an empty password in the
	// client's auth file makes the client itself prompt, so the
	// smoke uses arbitrary content — the helper-side empty case is
	// covered by TestVerifyAuthAttemptModes).
	{
		_, _, cmd, lf := startServer("s1", 51196, model.ProtocolSpec{OVPNMode: "certpass"},
			[]model.User{{ID: "u1", VPNUsername: "carol", OVPNModeOverride: "certonly"}})
		if !tryConnect(51196, "carol", "carol\nnot-checked\n") {
			t.Fatal("scenario 1: certonly-override user must connect with any password content")
		}
		stopServer(cmd, lf)
	}

	// Scenario 2: cert-only inbound, certpass-override user: right
	// password connects, wrong password is refused.
	{
		_, _, cmd, lf := startServer("s2", 51197, model.ProtocolSpec{OVPNMode: "cert"},
			[]model.User{{ID: "u2", VPNUsername: "dave", VPNPassword: "hunter2", OVPNModeOverride: "certpass"}})
		if tryConnect(51197, "dave", "dave\nwrong\n") {
			t.Fatal("scenario 2: wrong password must be refused")
		}
		if !tryConnect(51197, "dave", "dave\nhunter2\n") {
			t.Fatal("scenario 2: certpass-override user with the right password must connect")
		}
		stopServer(cmd, lf)
	}

	// Scenario 3: TOTP-required certpass inbound, certonly-override
	// user: the override must NOT bypass TOTP — no code is refused,
	// password+code connects.
	{
		seed := testSeed
		_, _, cmd, lf := startServer("s3", 51198, model.ProtocolSpec{OVPNMode: "certpass", OVPNTOTPRequired: true},
			[]model.User{{ID: "u3", VPNUsername: "erin", VPNPassword: "secret-9", VPNTOTPSecret: seed, OVPNModeOverride: "certonly"}})
		if tryConnect(51198, "erin", "erin\nsecret-9\n") {
			t.Fatal("scenario 3: certonly override must not bypass TOTP (no code must be refused)")
		}
		code, err := vpntotp.Code(seed, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !tryConnect(51198, "erin", "erin\nsecret-9"+code+"\n") {
			t.Fatal("scenario 3: password+current TOTP code must connect")
		}
		stopServer(cmd, lf)
	}

	// Scenario 4: lockout — threshold 3 wrong passwords lock the
	// username; the correct password is then refused too, and the
	// adapter drains a locked event.
	{
		threshold := 3
		a, instDir, cmd, lf := startServer("s4", 51199, model.ProtocolSpec{
			OVPNMode: "certpass", OVPNLockoutThreshold: &threshold,
		}, []model.User{{ID: "u4", VPNUsername: "gina", VPNPassword: "hunter2"}})
		for i := 0; i < 3; i++ {
			if tryConnect(51199, "gina", "gina\nbad\n") {
				t.Fatalf("scenario 4: wrong password attempt %d must be refused", i+1)
			}
		}
		if tryConnect(51199, "gina", "gina\nhunter2\n") {
			t.Fatal("scenario 4: correct password while locked must be refused")
		}
		stopServer(cmd, lf)
		raw, err := os.ReadFile(filepath.Join(instDir, lockoutsLogName))
		if err != nil || !strings.Contains(string(raw), "gina") {
			t.Fatalf("scenario 4: lockouts.log = %q, %v", raw, err)
		}
		found := false
		for _, ev := range a.DrainOVPNEvents() {
			if ev.Kind == model.OVPNEventLocked && ev.CN == "gina" && !ev.LockedUntil.IsZero() {
				found = true
			}
		}
		if !found {
			t.Fatal("scenario 4: drained events must include a locked event for gina")
		}
	}
}

func waitFor(t *testing.T, logPath, needle string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(logPath)
		if strings.Contains(string(raw), needle) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	raw, _ := os.ReadFile(logPath)
	t.Fatalf("server did not reach %q in %s:\n%s", needle, timeout, raw)
}
