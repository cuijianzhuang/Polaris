package openvpn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

// TestMain lets the test binary stand in for the agent binary:
// the rendered auth.sh execs "<helper> ovpn-auth <dir> <file>",
// and in tests the helper path falls back to os.Executable() —
// this binary. Dispatch the subcommand to RunAuthHelper exactly
// like the agent's main does, so script-level tests exercise the
// real chain instead of recursively running the test suite.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "ovpn-auth" {
		os.Exit(RunAuthHelper(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// TestVerifyAuthAttemptModes covers the five-column users.txt rows
// (ovpn-auth-batch2): per-user effective modes resolved by the
// panel, including the empty-username fallback to the certificate
// CN for clients that send no credentials.
func TestVerifyAuthAttemptModes(t *testing.T) {
	dir := t.TempDir()
	// carol: certonly-effective (override on a certpass inbound) —
	// any password field, or none, passes. dave: certpass-effective.
	// erin: certpass-effective but no password on file is rendered
	// by the adapter as an absent row; here the row carries an empty
	// password and must still refuse.
	writeUsers(t, dir, "carol\t\tcertonly\t-\t0\ndave\thunter2\tcertpass\t-\t0\nerin\t\tcertpass\t-\t0\n")
	now := time.Unix(1_700_000_010, 0)
	if !verifyAuthAttempt(dir, "carol", "anything", "carol", now) {
		t.Fatal("certonly user with an arbitrary password must pass")
	}
	if !verifyAuthAttempt(dir, "", "", "carol", now) {
		t.Fatal("certonly user with no credentials at all must pass via the CN fallback")
	}
	if verifyAuthAttempt(dir, "", "", "dave", now) {
		t.Fatal("certpass user with no credentials must fail")
	}
	if !verifyAuthAttempt(dir, "dave", "hunter2", "dave", now) {
		t.Fatal("certpass user with the right password must pass")
	}
	if verifyAuthAttempt(dir, "dave", "wrong", "dave", now) {
		t.Fatal("certpass user with a wrong password must fail")
	}
	if verifyAuthAttempt(dir, "erin", "", "erin", now) {
		t.Fatal("certpass user with no password on file must fail")
	}
	if verifyAuthAttempt(dir, "carol", "x", "dave", now) {
		t.Fatal("username != certificate CN must fail")
	}
}

// TestVerifyAuthAttemptTOTPOverride: a certonly override on a
// TOTP-required certpass inbound is rendered as certpass+TOTP by
// EffectiveOVPNMode; the helper must demand password+code.
func TestVerifyAuthAttemptTOTPOverride(t *testing.T) {
	dir := t.TempDir()
	writeUsers(t, dir, "frank\tsecret-9\tcertpass\t"+testSeed+"\t1\n")
	now := time.Unix(1_700_000_010, 0)
	code, err := vpntotp.Code(testSeed, now)
	if err != nil {
		t.Fatal(err)
	}
	if verifyAuthAttempt(dir, "frank", "secret-9", "frank", now) {
		t.Fatal("TOTP-flagged user without a code must fail")
	}
	if !verifyAuthAttempt(dir, "frank", "secret-9"+code, "frank", now) {
		t.Fatal("TOTP-flagged user with password+code must pass")
	}
}

// TestLockoutEngagesAndExpires drives the helper end to end through
// RunAuthHelper: failures count, the threshold locks, the correct
// password is refused while locked, and the lockout log line is
// written for the event drain.
func TestLockoutEngagesAndExpires(t *testing.T) {
	dir := t.TempDir()
	writeUsers(t, dir, "gina\thunter2\tcertpass\t-\t0\n")
	cfg := lockoutConfig{Threshold: 3, WindowSec: 600, LockSec: 900}
	writeLockoutConfig(t, dir)

	attempt := func(pw string) int {
		t.Helper()
		f := filepath.Join(dir, "via.txt")
		if err := os.WriteFile(f, []byte("gina\n"+pw+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("common_name", "gina")
		return RunAuthHelper([]string{dir, f})
	}
	if attempt("bad") != 1 || attempt("bad") != 1 {
		t.Fatal("wrong passwords must fail")
	}
	if attempt("hunter2") != 0 {
		t.Fatal("correct password below the threshold must pass (and clear the count)")
	}
	if attempt("bad") != 1 || attempt("bad") != 1 || attempt("bad") != 1 {
		t.Fatal("wrong passwords must fail")
	}
	if !lockoutActive(dir, "gina") {
		t.Fatal("third failure inside the window must engage the lock")
	}
	if attempt("hunter2") != 1 {
		t.Fatal("correct password while locked must be refused")
	}
	logRaw, err := os.ReadFile(filepath.Join(dir, lockoutsLogName))
	if err != nil || !strings.Contains(string(logRaw), "gina") {
		t.Fatalf("lockouts.log must record the engagement: %v %q", err, logRaw)
	}
	// Failures while locked must not extend the lock: recording
	// another failure must not re-engage it.
	if _, locked := recordLockoutFailure(dir, "gina", cfg); locked {
		t.Fatal("recording while locked must not re-engage/extend")
	}
}

func writeLockoutConfig(t *testing.T, dir string) {
	t.Helper()
	raw := []byte(`{"threshold":3,"windowSec":600,"lockSec":900}`)
	if err := os.WriteFile(filepath.Join(dir, lockoutConfigName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestWriteAuthFilesModes checks the rendered users.txt rows and
// that a pure certificate-only inbound without overrides renders
// no auth material at all (pre-batch2 shape).
func TestWriteAuthFilesModes(t *testing.T) {
	mkInbound := func(mode string, users ...model.User) model.Inbound {
		return model.Inbound{Tag: "ovpn-test", Protocol: model.ProtocolSpec{
			Type: model.ProtoOpenVPN, OVPNMode: mode,
		}, Users: users}
	}
	dir := t.TempDir()
	in := mkInbound("certpass",
		model.User{VPNUsername: "carol"}, // certonly override below
		model.User{VPNUsername: "dave", VPNPassword: "hunter2"},
		model.User{VPNUsername: "erin", OVPNModeOverride: "certpass"}, // no password: row omitted
	)
	in.Users[0].OVPNModeOverride = "certonly"
	if err := writeAuthFiles(in, dir, "/bin/true"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "users.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(rows) != 2 {
		t.Fatalf("want 2 rows (erin omitted), got %q", rows)
	}
	if !strings.HasPrefix(rows[0], "carol\t\tcertonly\t") {
		t.Fatalf("carol row must be certonly with empty password: %q", rows[0])
	}
	if !strings.HasPrefix(rows[1], "dave\thunter2\tcertpass\t") {
		t.Fatalf("dave row must be certpass: %q", rows[1])
	}
	if _, err := os.Stat(filepath.Join(dir, lockoutConfigName)); err != nil {
		t.Fatalf("lockout config must be rendered: %v", err)
	}

	plain := mkInbound("cert", model.User{VPNUsername: "fred", VPNPassword: "x"})
	if ovpnNeedsAuth(plain) {
		t.Fatal("pure cert-only inbound without overrides must not need the auth hook")
	}
	withOverride := mkInbound("cert", model.User{VPNUsername: "fred", VPNPassword: "x", OVPNModeOverride: "certpass"})
	if !ovpnNeedsAuth(withOverride) {
		t.Fatal("certpass override on a cert-only inbound must render the auth hook")
	}
}
