package panel

import (
	"errors"
	"fmt"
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

// --- direct grants ---

// userRDReq is the direct-grant remote-desktop entitlement group of
// an updateUser request (design remote-desktop §5). A nil group
// leaves the entitlement untouched; inside the group a nil field
// keeps its current value, except ExpireAt: absent = unchanged,
// null = follow the account expiry, a value = set — the
// userGameReq discipline.
type userRDReq struct {
	Enabled     *bool       `json:"enabled"`
	MaxSessions *int        `json:"maxSessions"`
	ExpireAt    **time.Time `json:"expireAt"`
	Convert     bool        `json:"convert"` // take a plan-managed entitlement over as a direct grant
}

// applyRDGrant validates a direct grant and applies it to u in
// memory, returning an audit detail. It is applyGameGrant's shape
// for the RD entitlement: a plan-managed entitlement (RDSource
// "plan") is read-only here — the admin must convert it first,
// which copies the current values into a grant detached from the
// plan. Switching the entitlement off revokes: the source clears
// with it, and the same audit action records the revocation. A
// plan application later overwrites a grant whole and audits the
// overwrite (rd.grant_overwritten_by_plan, see applyPlan) — that
// rule is #722's and is not changed here.
func applyRDGrant(u *store.User, req *userRDReq) (string, error) {
	if u.RDSource == "plan" && !req.Convert {
		return "", errors.New("该用户的远程桌面权益由套餐管理，请先转为直授")
	}
	ent := u.RDEntitlement
	if req.Enabled != nil {
		ent.RDEnabled = *req.Enabled
	}
	if req.MaxSessions != nil {
		ent.RDMaxSessions = *req.MaxSessions
	}
	if err := validRDEntitlement(&ent); err != nil {
		return "", err
	}
	prev := u.RDSource
	u.RDEntitlement = ent
	if req.ExpireAt != nil {
		u.RDExpireAt = *req.ExpireAt
	}
	if ent.RDEnabled {
		u.RDSource = "grant"
	} else {
		u.RDSource = ""
	}
	maxLabel := fmt.Sprintf("%d 路", ent.RDMaxSessions)
	if ent.RDMaxSessions == 0 {
		maxLabel = fmt.Sprintf("默认 %d 路", defaultRDMaxSessions)
	}
	detail := fmt.Sprintf("来源 %s → %s：允许远程桌面 %v，并发上限 %s",
		orDefault(prev, "无"), orDefault(u.RDSource, "无"), ent.RDEnabled, maxLabel)
	if u.RDExpireAt != nil && ent.RDEnabled {
		detail += "，远程桌面到期 " + u.RDExpireAt.Format("2006-01-02")
	}
	return detail, nil
}
