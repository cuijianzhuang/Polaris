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

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

// Authentication for OpenVPN inbounds whose rendered server.conf
// carries auth-user-pass-verify (ovpn-auth-batch2 unified the
// paths): auth.sh always execs the agent binary's "ovpn-auth"
// subcommand, which lands here. Before this batch the plain
// password check compared in shell and only the TOTP path came
// here; the shell script could not express the two features this
// batch adds — per-user mode overrides (users.txt rows carry an
// effective mode) and the failure lockout (stateful, flock-
// guarded) — so both verify paths now share this one Go
// implementation. The chain the daemon sees is unchanged
// (auth-user-pass-verify via-file, exit code is the verdict), and
// the non-lockout verdicts are exactly the shell script's: the
// typed username must equal the certificate CN and the password
// must match, compared in constant time now.
//
// users.txt rows are tab-separated, five columns since this
// batch: username, VPN password, effective mode ("certonly" /
// "certpass", resolved by the panel + adapter via
// model.ProtocolSpec.EffectiveOVPNMode), TOTP seed or "-", and a
// TOTP flag ("1" when this user must append a code). Two legacy
// shapes stay readable so a directory rendered by an older agent
// keeps verifying until the next Render: two columns (plain
// certpass) and three columns (certpass + TOTP, third is the
// seed). A certonly row accepts any password field — including
// none: a client that sends no credentials at all reaches the
// helper with an empty username, which falls back to the
// certificate CN, so a certonly user connects without a password
// prompt while a certpass user in the same situation is refused
// (no password to match).
//
// TOTP (ovpn-totp): on a TOTP-flagged row the password field must
// carry password+6-digit code; an unbound user ("-" seed) always
// refuses. Replay protection is a per-instance state file
// (totp-state.json in the inbound directory) holding the highest
// accepted time step per username; a code whose step is not newer
// than the recorded one is refused. Boundary, stated plainly: the
// state is node-local and single-machine — wiping the inbound
// directory (node reinstall) forgets used steps, and two daemons
// never share one directory, so the guarantee is "one code, one
// login, per node instance dir", which is the deployment shape
// Polaris renders (one daemon per inbound per node). The ±1-step
// window bounds any residual risk to ~90 seconds around a wipe.
//
// Lockout (lockout.go): failed attempts are counted per username
// and lock the username for a configured duration once the
// threshold is reached inside the window; while locked even the
// correct password is refused. A failed attempt is refused
// (exit 1), the daemon logs its usual AUTH_FAILED line, and
// RunAuthHelper also appends to auth-failures.log so the failure
// lands in the panel's connection-event history (see
// logAuthFailure); a lock engagement additionally appends to
// lockouts.log, drained as a "locked" event.

// unboundMarker is the users.txt seed column for a served user who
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
	dir := args[0]
	raw, err := os.ReadFile(args[1])
	if err != nil {
		return 1
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	username, field := "", ""
	if len(lines) > 0 {
		username = lines[0]
	}
	if len(lines) > 1 {
		field = lines[1]
	}
	commonName := os.Getenv("common_name")
	// The lockout and the failure log key on the attempted
	// identity: the typed username, or the certificate CN when the
	// client sent no credentials at all.
	identity := username
	if identity == "" {
		identity = commonName
	}
	cfg := loadLockoutConfig(dir)
	if cfg.enabled() && identity != "" && lockoutActive(dir, identity) {
		logAuthFailure(dir, identity)
		return 1
	}
	if verifyAuthAttempt(dir, username, field, commonName, time.Now()) {
		if cfg.enabled() && identity != "" {
			clearLockoutFailures(dir, identity)
		}
		return 0
	}
	logAuthFailure(dir, identity)
	if cfg.enabled() && identity != "" {
		if until, locked := recordLockoutFailure(dir, identity, cfg); locked {
			logLockout(dir, identity, until)
		}
	}
	return 1
}

// logAuthFailure appends one tab-separated line
// "<unix>\t<username>\t<common_name>\t<ip>" to auth-failures.log in
// the instance dir — the same record the pre-batch2 plain shell
// hook's fail() wrote (openvpn.go), so the event drain (events.go)
// sees failures from every verify path. Best-effort by design: a
// logging error must never change the verdict, so every failure
// here is swallowed.
func logAuthFailure(dir, username string) {
	line := fmt.Sprintf("%d\t%s\t%s\t%s\n", time.Now().Unix(), username, os.Getenv("common_name"), os.Getenv("untrusted_ip"))
	f, err := os.OpenFile(filepath.Join(dir, authFailuresName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

// userRow is one parsed users.txt credentials row.
type userRow struct {
	password string
	mode     string // model.OVPNModeCertOnly / model.OVPNModeCertPass (effective)
	seed     string // TOTP seed or unboundMarker; "" when the row carries none
	totp     bool   // this user must append a TOTP code to the password
}

// parseUserRow parses one users.txt line for username, accepting
// the current five-column shape and the two legacy shapes (see the
// package comment above).
func parseUserRow(line, username string) (userRow, bool) {
	parts := strings.Split(line, "\t")
	if len(parts) == 0 || parts[0] != username {
		return userRow{}, false
	}
	switch {
	case len(parts) >= 5:
		return userRow{password: parts[1], mode: parts[2], seed: parts[3], totp: parts[4] == "1"}, true
	case len(parts) == 3: // legacy TOTP row: user, password, seed
		return userRow{password: parts[1], mode: model.OVPNModeCertPass, seed: parts[2], totp: true}, true
	case len(parts) == 2: // legacy plain row: user, password
		return userRow{password: parts[1], mode: model.OVPNModeCertPass}, true
	}
	return userRow{}, false
}

func loadUserRow(dir, username string) (userRow, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "users.txt"))
	if err != nil {
		return userRow{}, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if row, ok := parseUserRow(line, username); ok {
			return row, true
		}
	}
	return userRow{}, false
}

// verifyAuthAttempt checks one login against dir/users.txt. The
// typed username must equal the certificate CN (unchanged from the
// shell script), except that an empty typed username — a client
// that sent no credentials — falls back to the CN, which only a
// certonly row can accept. A certpass row then demands the
// password match, plus a fresh TOTP code when the row is
// TOTP-flagged.
func verifyAuthAttempt(dir, username, field, commonName string, now time.Time) bool {
	if commonName == "" {
		return false
	}
	if username != "" && username != commonName {
		return false
	}
	row, ok := loadUserRow(dir, commonName)
	if !ok {
		return false
	}
	if row.mode == model.OVPNModeCertOnly {
		return true
	}
	// certpass: a user with no VPN password on file can never
	// authenticate (the panel documents this for certpass
	// overrides on certificate-only inbounds).
	if row.password == "" {
		return false
	}
	if !row.totp {
		return subtle.ConstantTimeCompare([]byte(field), []byte(row.password)) == 1
	}
	if row.seed == "" || row.seed == unboundMarker {
		return false // TOTP required but not bound
	}
	pw, code, ok := vpntotp.SplitField(field)
	if !ok {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(pw), []byte(row.password)) != 1 {
		return false
	}
	step, ok := vpntotp.MatchStep(row.seed, code, now)
	if !ok {
		return false
	}
	return claimStep(dir, commonName, step)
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
