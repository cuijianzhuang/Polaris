package openvpn

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

// TOTP second-factor verification for certificate+password inbounds
// (ovpn-totp). The daemon still calls the rendered auth.sh through
// auth-user-pass-verify via-file — the exact chain the plain
// password check has always used — but on a TOTP-required inbound
// auth.sh execs the agent binary's "ovpn-auth" subcommand, which
// lands here. Keeping the check in Go (instead of shell + openssl)
// makes the window / replay / splitting rules the same code the
// panel binds with, and unit-testable.
//
// users.txt gains a third tab-separated column on such inbounds:
// the user's base32 TOTP seed, or "-" for a user who has not bound
// one. "-" always refuses: on a TOTP-required inbound an unbound
// user must not connect (the portal tells them to bind first).
//
// Replay protection is a per-instance state file (totp-state.json
// in the inbound directory) holding the highest accepted time step
// per username; a code whose step is not newer than the recorded
// one is refused. Boundary, stated plainly: the state is node-local
// and single-machine — wiping the inbound directory (node reinstall)
// forgets used steps, and two daemons never share one directory, so
// the guarantee is "one code, one login, per node instance dir",
// which is the deployment shape Polaris renders (one daemon per
// inbound per node). The ±1-step window bounds any residual risk to
// ~90 seconds around a wipe.
//
// Failure handling: a failed attempt is refused (exit 1), the
// daemon logs its usual AUTH_FAILED line, and RunAuthHelper also
// appends to auth-failures.log so the failure lands in the panel's
// connection-event history (the plain shell hook records it the
// same way; see logAuthFailure). The verify hook has
// never had a failure counter — the pre-TOTP shell script had none
// either — so no new lockout machinery is introduced here; online
// brute force against a 6-digit code inside a 30-second step still
// has to pass the password half first, and panel-side login bans
// remain the throttling layer for the accounts themselves.

// unboundMarker is the users.txt third column for a served user who
// has not bound a TOTP seed.
const unboundMarker = "-"

// RunAuthHelper is the polaris-agent "ovpn-auth" subcommand:
// argv = [instanceDir, credentialsFile]. It returns the process
// exit code (0 = accept, 1 = refuse) for auth.sh to propagate.
// Every error path refuses: the helper fails closed.
func RunAuthHelper(args []string) int {
	if len(args) != 2 {
		return 1
	}
	raw, err := os.ReadFile(args[1])
	if err != nil {
		return 1
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(lines) < 2 {
		return 1
	}
	if !verifyAuthAttempt(args[0], lines[0], lines[1], os.Getenv("common_name"), time.Now()) {
		logAuthFailure(args[0], lines[0])
		return 1
	}
	return 0
}

// logAuthFailure appends one tab-separated line
// "<unix>\t<username>\t<common_name>\t<ip>" to auth-failures.log in
// the instance dir — the same record the plain shell hook's fail()
// writes (openvpn.go), so the event drain (events.go) sees TOTP-mode
// failures too. Best-effort by design: a logging error must never
// change the verdict, so every failure here is swallowed.
func logAuthFailure(dir, username string) {
	line := fmt.Sprintf("%d\t%s\t%s\t%s\n", time.Now().Unix(), username, os.Getenv("common_name"), os.Getenv("untrusted_ip"))
	f, err := os.OpenFile(filepath.Join(dir, authFailuresName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

// verifyAuthAttempt checks one login against dir/users.txt: the
// typed username must equal the certificate CN (unchanged from the
// shell script), the password half must match, and — for a bound
// user — the trailing 6 digits of the password field must be a
// fresh TOTP code for the user's seed.
func verifyAuthAttempt(dir, username, field, commonName string, now time.Time) bool {
	if username == "" || username != commonName {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(dir, "users.txt"))
	if err != nil {
		return false
	}
	var password, seed string
	found := false
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 3 || parts[0] != username {
			continue
		}
		password, seed, found = parts[1], parts[2], true
		break
	}
	if !found || seed == "" || seed == unboundMarker {
		return false // unknown here, or TOTP required but not bound
	}
	pw, code, ok := vpntotp.SplitField(field)
	if !ok {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(pw), []byte(password)) != 1 {
		return false
	}
	step, ok := vpntotp.MatchStep(seed, code, now)
	if !ok {
		return false
	}
	return claimStep(dir, username, step)
}

// claimStep records step as username's latest accepted step and
// reports whether it was fresh (strictly newer than the previously
// accepted one). The state file is locked across the
// read-check-write so two daemon verify calls racing the same code
// cannot both claim it.
func claimStep(dir, username string, step int64) bool {
	lockPath := filepath.Join(dir, "totp-state.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return false
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	statePath := filepath.Join(dir, "totp-state.json")
	state := map[string]int64{}
	if raw, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(raw, &state) // corrupt state restarts empty; window bounds the risk
	}
	if last, seen := state[username]; seen && step <= last {
		return false // replayed (or older) code
	}
	state[username] = step
	raw, err := json.Marshal(state)
	if err != nil {
		return false
	}
	tmp := statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return false
	}
	return os.Rename(tmp, statePath) == nil
}
