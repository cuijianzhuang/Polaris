package panel

import (
	"errors"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Remote desktop, batch R0 (design docs/design/remote-desktop.md):
// plan entitlement, the session ledger and the control-plane
// signalling live here and in rd_session.go. The desktop client
// (host / controller) is a later batch in its own repo; nothing in
// this batch moves media.

// defaultRDMaxSessions is the design §5 concurrency default: a
// plan whose RDMaxSessions is 0 grants this many concurrent
// sessions per user (controller and host roles counted together).
const defaultRDMaxSessions = 2

// validRDEntitlement checks a plan template's remote-desktop
// fields at save time (the validGameEntitlement shape).
func validRDEntitlement(e *store.RDEntitlement) error {
	switch {
	case e.RDMaxSessions < 0:
		return errors.New("远程桌面并发会话数不能为负")
	case e.RDMaxSessions > 64:
		return errors.New("远程桌面并发会话数不能超过 64")
	}
	return nil
}

// userRDAllowed reports whether u's materialised remote-desktop
// entitlement is live right now: granted (by plan or direct grant),
// switched on, and within both the entitlement's own expiry and
// the account expiry. Account status (disabled / deleted) is a
// separate check — rdAccountOK — because the session flow reports
// the two failures under different reason codes (design §10).
func userRDAllowed(u *store.User, now time.Time) bool {
	if u == nil || u.RDSource == "" || !u.RDEnabled {
		return false
	}
	if u.RDExpireAt != nil && now.After(*u.RDExpireAt) {
		return false
	}
	if u.ExpireAt != nil && now.After(*u.ExpireAt) {
		return false
	}
	return true
}

// rdAccountOK reports whether the account itself may take part in
// a session at all: the row exists and is not disabled (the
// panel's stored account status, the same check member login and
// the game config gate use). Deletion surfaces as a failed load
// at the call site.
func rdAccountOK(u *store.User) bool {
	return u != nil && u.Status != "disabled"
}

// rdMaxSessions resolves the user's concurrency cap: the
// materialised template value, or the design default when the
// template left it at 0.
func rdMaxSessions(u *store.User) int {
	if u != nil && u.RDMaxSessions > 0 {
		return u.RDMaxSessions
	}
	return defaultRDMaxSessions
}
