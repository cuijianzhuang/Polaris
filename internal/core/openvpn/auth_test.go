package openvpn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

const testSeed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // RFC 6238 vector secret

func writeUsers(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "users.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyAuthAttempt(t *testing.T) {
	dir := t.TempDir()
	// alice is bound (seed), bob is served but unbound ("-").
	writeUsers(t, dir, "alice\tsecret-1\t"+testSeed+"\nbob\thunter2\t-\n")
	now := time.Unix(1_700_000_010, 0)
	code, err := vpntotp.Code(testSeed, now)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := vpntotp.CodeAt(testSeed, now.Unix()/vpntotp.Period-2)
	if err != nil {
		t.Fatal(err)
	}

	if !verifyAuthAttempt(dir, "alice", "secret-1"+code, "alice", now) {
		t.Fatal("bound user with password+current code must pass")
	}
	if verifyAuthAttempt(dir, "alice", "secret-1"+code, "alice", now) {
		t.Fatal("the same code a second time is a replay and must fail")
	}
	if verifyAuthAttempt(dir, "alice", "secret-1"+"000000", "alice", now) {
		if c, _ := vpntotp.Code(testSeed, now); c != "000000" {
			t.Fatal("wrong code must fail")
		}
	}
	if verifyAuthAttempt(dir, "alice", "secret-1"+stale, "alice", now) {
		t.Fatal("code from two steps ago (outside the window) must fail")
	}
	if verifyAuthAttempt(dir, "alice", "wrong-pw"+code, "alice", now) {
		t.Fatal("wrong password with a valid code must fail")
	}
	if verifyAuthAttempt(dir, "alice", "secret-1", "alice", now) {
		t.Fatal("password without a code must fail for a bound user")
	}
	if verifyAuthAttempt(dir, "bob", "hunter2"+code, "bob", now) {
		t.Fatal("unbound user must fail on a TOTP-required inbound")
	}
	if verifyAuthAttempt(dir, "alice", "secret-1"+code, "mallory", now) {
		t.Fatal("username != certificate CN must fail")
	}
	// The next step's code is fresh again (and inside the window).
	next, err := vpntotp.CodeAt(testSeed, now.Unix()/vpntotp.Period+1)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyAuthAttempt(dir, "alice", "secret-1"+next, "alice", now) {
		t.Fatal("next step's code must pass after the current one was used")
	}
}

func TestVerifyAuthAttemptPasswordEndingInDigits(t *testing.T) {
	dir := t.TempDir()
	writeUsers(t, dir, "carol\tpass123\t"+testSeed+"\n")
	now := time.Unix(1_700_000_010, 0)
	code, err := vpntotp.Code(testSeed, now)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyAuthAttempt(dir, "carol", "pass123"+code, "carol", now) {
		t.Fatal("password ending in digits + appended code must pass")
	}
}

func TestRenderTOTPRequiredAuthFiles(t *testing.T) {
	a := New(core.Options{WorkDir: t.TempDir()})
	spec := ovpnSpec()
	spec.Inbounds[0].Protocol.OVPNMode = "certpass"
	spec.Inbounds[0].Protocol.OVPNTOTPRequired = true
	spec.Inbounds[0].Users = []model.User{
		{ID: "u1", VPNUsername: "alice", VPNPassword: "pw-1", VPNTOTPSecret: testSeed},
		{ID: "u2", VPNUsername: "bob", VPNPassword: "pw-2"}, // unbound
	}
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.opt.WorkDir, "ovpn-ovpn-jp")
	users, err := os.ReadFile(filepath.Join(dir, "users.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "alice\tpw-1\tcertpass\t" + testSeed + "\t1\nbob\tpw-2\tcertpass\t-\t1\n"
	if string(users) != want {
		t.Fatalf("users.txt = %q, want %q", users, want)
	}
	script, err := os.ReadFile(filepath.Join(dir, "auth.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), "ovpn-auth") {
		t.Fatalf("auth.sh must exec the ovpn-auth helper:\n%s", script)
	}
	conf, _ := os.ReadFile(filepath.Join(dir, "server.conf"))
	if !strings.Contains(string(conf), "auth-user-pass-verify") {
		t.Fatalf("server.conf lost the verify hook:\n%s", conf)
	}
}

func TestRunAuthHelperEndToEnd(t *testing.T) {
	dir := t.TempDir()
	writeUsers(t, dir, "alice\tsecret-1\t"+testSeed+"\n")
	code, err := vpntotp.Code(testSeed, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cred := filepath.Join(dir, "cred.txt")
	if err := os.WriteFile(cred, []byte("alice\nsecret-1"+code+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("common_name", "alice")
	if rc := RunAuthHelper([]string{dir, cred}); rc != 0 {
		t.Fatalf("RunAuthHelper rc = %d, want 0", rc)
	}
	if rc := RunAuthHelper([]string{dir, cred}); rc != 1 {
		t.Fatalf("replayed credentials rc = %d, want 1", rc)
	}
	if rc := RunAuthHelper([]string{dir}); rc != 1 {
		t.Fatalf("bad argv rc = %d, want 1", rc)
	}
	if rc := RunAuthHelper([]string{dir, filepath.Join(dir, "missing")}); rc != 1 {
		t.Fatalf("missing cred file rc = %d, want 1", rc)
	}
}
