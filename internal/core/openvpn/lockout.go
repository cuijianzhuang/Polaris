package openvpn

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Password-failure lockout for the OpenVPN verify hook
// (ovpn-auth-batch2). This is a hook-side mechanism only: it lives
// in the inbound's node-local directory, counts failed
// auth-user-pass-verify attempts per username, and refuses even
// the correct password while a lock is active. It deliberately
// does NOT reuse the panel's login-ban machinery — panel bans
// guard panel accounts (and would need a panel round-trip from a
// per-login hook); this lockout guards one daemon's password
// check, on the node, with no panel involvement, and it never
// affects panel login, subscriptions or any other auth path.
//
// Parameters come from the inbound (threshold / window / lock
// minutes, resolved by model.ProtocolSpec.OVPNLockout) and are
// rendered next to users.txt as auth-lockout.json by
// writeAuthFiles, so the helper — a short-lived process per login
// attempt — reads its policy from disk like it reads the
// credentials. A missing or corrupt config falls back to the
// model defaults: an upgrade that renders the new auth.sh before
// the config lands must not silently lose the lockout.
//
// State is lockout-state.json in the inbound directory:
// per-username failure timestamps inside the window plus the
// active lock's expiry. All read-modify-write cycles run under an
// flock on lockout-state.lock with the same discipline as the
// TOTP replay state (claimStep): the daemon may run verify hooks
// concurrently, and two racing failures must both count.

const (
	lockoutConfigName = "auth-lockout.json"
	lockoutStateName  = "lockout-state.json"
	lockoutLockName   = "lockout-state.lock"
	lockoutsLogName   = "lockouts.log"
)

// lockoutConfig is the rendered policy file (auth-lockout.json).
type lockoutConfig struct {
	Threshold int `json:"threshold"` // attempts inside the window that trigger a lock; 0 = disabled
	WindowSec int `json:"windowSec"` // counting window
	LockSec   int `json:"lockSec"`   // lock duration once triggered
}

func (c lockoutConfig) enabled() bool {
	return c.Threshold > 0 && c.WindowSec > 0 && c.LockSec > 0
}

// defaultLockoutConfig mirrors model.ProtocolSpec.OVPNLockout's
// resolution for an inbound whose fields are all unset.
func defaultLockoutConfig() lockoutConfig {
	t, w, l := model.ProtocolSpec{}.OVPNLockout()
	return lockoutConfig{Threshold: t, WindowSec: w * 60, LockSec: l * 60}
}

// lockoutConfigFor resolves an inbound's lockout parameters into
// the on-disk policy shape.
func lockoutConfigFor(p model.ProtocolSpec) lockoutConfig {
	t, w, l := p.OVPNLockout()
	return lockoutConfig{Threshold: t, WindowSec: w * 60, LockSec: l * 60}
}

// loadLockoutConfig reads the rendered policy; any failure yields
// the defaults (fail towards the documented default posture, not
// towards "off": the config is written by the same Render that
// writes users.txt, so a missing file means a pre-batch2 directory
// whose TOTP auth.sh already execs this helper).
func loadLockoutConfig(dir string) lockoutConfig {
	raw, err := os.ReadFile(filepath.Join(dir, lockoutConfigName))
	if err != nil {
		return defaultLockoutConfig()
	}
	var cfg lockoutConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return defaultLockoutConfig()
	}
	return cfg
}

// lockoutEntry is one username's lockout state: the failure
// instants still inside the counting window, and the active
// lock's expiry (zero when not locked).
type lockoutEntry struct {
	Fails       []int64 `json:"fails,omitempty"` // unix seconds
	LockedUntil int64   `json:"lockedUntil,omitempty"`
}

type lockoutState map[string]*lockoutEntry

// withLockoutState runs fn against the inbound's lockout state
// under the state flock, persisting when fn reports a change. It
// returns fn's verdict. Any I/O failure makes the whole call
// report false (fail closed for the lock check, fail silent for
// recording — recording errors never change a verdict by
// themselves; callers combine the results).
func withLockoutState(dir string, fn func(st lockoutState, now time.Time) (verdict, changed bool)) bool {
	lf, err := os.OpenFile(filepath.Join(dir, lockoutLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return false
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	statePath := filepath.Join(dir, lockoutStateName)
	st := lockoutState{}
	if raw, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(raw, &st) // corrupt state restarts empty; the window bounds the risk
	}
	verdict, changed := fn(st, time.Now())
	if changed {
		if raw, err := json.Marshal(st); err == nil {
			tmp := statePath + ".tmp"
			if err := os.WriteFile(tmp, raw, 0o600); err == nil {
				_ = os.Rename(tmp, statePath)
			}
		}
	}
	return verdict
}

// lockoutActive reports whether username is currently locked in
// dir. An expired lock is cleared lazily here.
func lockoutActive(dir, username string) bool {
	return withLockoutState(dir, func(st lockoutState, now time.Time) (bool, bool) {
		e, ok := st[username]
		if !ok || e.LockedUntil == 0 {
			return false, false
		}
		if now.Unix() < e.LockedUntil {
			return true, false
		}
		delete(st, username) // lock expired; the failure history goes with it
		return false, true
	})
}

// recordLockoutFailure counts one failed attempt for username
// under cfg and reports (lockedUntil, true) when this failure
// engaged the lock. Failures arriving while a lock is already
// active do not extend it (the helper refuses before verifying,
// so this is only a race guard).
func recordLockoutFailure(dir, username string, cfg lockoutConfig) (time.Time, bool) {
	var until time.Time
	locked := withLockoutState(dir, func(st lockoutState, now time.Time) (bool, bool) {
		e, ok := st[username]
		if !ok {
			e = &lockoutEntry{}
			st[username] = e
		}
		if e.LockedUntil > now.Unix() {
			return false, false // already locked; do not extend
		}
		cutoff := now.Unix() - int64(cfg.WindowSec)
		kept := e.Fails[:0]
		for _, ts := range e.Fails {
			if ts > cutoff {
				kept = append(kept, ts)
			}
		}
		e.Fails = append(kept, now.Unix())
		if len(e.Fails) >= cfg.Threshold {
			e.LockedUntil = now.Unix() + int64(cfg.LockSec)
			e.Fails = nil
			until = time.Unix(e.LockedUntil, 0).UTC()
			return true, true
		}
		return false, true
	})
	return until, locked
}

// clearLockoutFailures forgets username's counted failures after a
// successful authentication, so a user who finally typed the right
// password starts from zero. It never clears an active lock (a
// success cannot occur while locked — the helper refuses first —
// so a locked entry here would be a race; leave it alone).
func clearLockoutFailures(dir, username string) {
	withLockoutState(dir, func(st lockoutState, now time.Time) (bool, bool) {
		e, ok := st[username]
		if !ok {
			return false, false
		}
		if e.LockedUntil > now.Unix() {
			return false, false
		}
		delete(st, username)
		return false, true
	})
}

// logLockout appends one tab-separated line
// "<unix>\t<username>\t<common_name>\t<ip>\t<locked-until unix>"
// to lockouts.log in the instance dir, drained by events.go into a
// "locked" history event. Best-effort like logAuthFailure: a
// logging error must never change the verdict.
func logLockout(dir, username string, until time.Time) {
	line := fmt.Sprintf("%d\t%s\t%s\t%s\t%d\n", time.Now().Unix(), username, os.Getenv("common_name"), os.Getenv("untrusted_ip"), until.Unix())
	f, err := os.OpenFile(filepath.Join(dir, lockoutsLogName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}
