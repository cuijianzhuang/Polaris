package panel

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Game session folding (design docs/design/game-acceleration.md D6).
// Session deltas arrive on the traffic queue and are folded inside
// ingestTraffic's transaction, so the queue cursor's exactly-once
// guarantee covers them; the per-session sequence check below is the
// second belt for replays that arrive in a different batch.
//
// Billing rules, all in the under-charge direction:
//   - Minutes are per session: the credited seconds of one session
//     are rounded up to whole minutes; an open session's estimate is
//     maintained the same way, so quota judgment mid-session already
//     counts the running session's rounded minutes.
//   - The credited cumulative never exceeds the wall-clock span the
//     deltas themselves span (their CollectedAt values, never panel
//     arrival times — a delayed retransmission is not mis-capped),
//     times the connection-weight cap, plus one report period of
//     slack for the accrual before the first delta.
//   - Only the difference against the session's already-billed
//     minutes is charged, via one atomic increment, so concurrent
//     folds from two nodes never lose each other's minutes.
//   - §10's open clawback question is settled by the design's own
//     default: the tail of a session that crosses exhaustion is
//     folded and charged, nothing is ever retroactively adjusted —
//     no clawback.

const (
	// gameSessionPeriod is the report period D6's caps and closing
	// rules are written in: the agent calibrates sessions on its
	// 20-second online loop.
	gameSessionPeriod = 20 * time.Second
	// gameSessionLostAfter is how long a session may go unreported
	// before the panel closes it as agent_lost: two report periods.
	gameSessionLostAfter = 2 * gameSessionPeriod
)

// sameStringSet compares two string lists as sets (order-free).
func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, x := range a {
		seen[x] = true
	}
	for _, x := range b {
		if !seen[x] {
			return false
		}
	}
	return true
}

// gameWeightCap is the connection-count weight a user's sessions are
// credited at most (D6): the entitlement's device count, else the
// account device limit, else 4. The agent weights by the observed
// count; this cap is the binding one — the agent has no channel to
// learn the plan's device count.
func gameWeightCap(u *store.User) int64 {
	if u.GameDevices > 0 {
		return int64(u.GameDevices)
	}
	if u.DeviceLimit > 0 {
		return int64(u.DeviceLimit)
	}
	return 4
}

// foldGameSessions folds accepted batches' session deltas, in order,
// inside the ingest transaction. It returns the users whose time pool
// this fold exhausted (the caller republishes their nodes after the
// transaction commits, so the identity stops being pushed and new
// sessions are refused; connections already up are not torn down —
// plan A).
func (s *Server) foldGameSessions(tx *gorm.DB, nodeID string, deltas []*polarisv1.GameSessionDelta, now time.Time) ([]string, error) {
	var exhausted []string
	seen := map[string]bool{}
	for _, d := range deltas {
		uid, err := s.foldGameSessionDelta(tx, nodeID, d, now)
		if err != nil {
			return nil, err
		}
		if uid != "" && !seen[uid] {
			seen[uid] = true
			exhausted = append(exhausted, uid)
		}
	}
	return exhausted, nil
}

func (s *Server) foldGameSessionDelta(tx *gorm.DB, nodeID string, d *polarisv1.GameSessionDelta, now time.Time) (string, error) {
	if d == nil || d.SessionId == "" || !strings.HasSuffix(d.Identity, "#game") {
		return "", nil
	}
	userID := mainIdentity(d.Identity)
	var u store.User
	if err := tx.First(&u, "id = ?", userID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", nil // user deleted since the session ran
		}
		return "", err
	}
	collected := now
	if d.CollectedAt > 0 {
		collected = time.Unix(d.CollectedAt, 0).UTC()
	}
	var row store.GameSession
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("node_id = ? AND session_id = ?", nodeID, d.SessionId).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row = store.GameSession{
			ID: store.NewID(), SessionID: d.SessionId, NodeID: nodeID,
			UserID: userID, Identity: d.Identity,
			StartedAt: now, LastSeenAt: now, FirstCollectedAt: collected,
			State: "open",
		}
		if err := tx.Create(&row).Error; err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if row.State == "closed" || d.Seq <= row.LastSeq {
		return "", nil // already final, or a replay / late arrival
	}
	// Wall-clock cap (D6): the credited cumulative may not exceed the
	// span between the session's first and this delta's collection
	// times, weighted, plus one period of slack.
	span := collected.Sub(row.FirstCollectedAt)
	if span < 0 {
		span = 0
	}
	capCum := int64((span + gameSessionPeriod).Seconds()) * gameWeightCap(&u)
	credited := row.CreditedSec
	if d.Seconds > credited {
		credited = min(d.Seconds, capCum)
	}
	if credited < row.CreditedSec {
		credited = row.CreditedSec // the credited total never moves backwards
	}
	newBilled := (credited + 59) / 60
	charge := u.GameBillingMode == "time"
	if charge && newBilled > row.BilledMin {
		mins := newBilled - row.BilledMin
		if err := tx.Model(&store.User{}).Where("id = ?", userID).
			Update("game_time_used_sec", gorm.Expr("game_time_used_sec + ?", mins*60)).Error; err != nil {
			return "", err
		}
		u.GameTimeUsedSec += mins * 60
	}
	// The billed baseline advances even when nothing is charged
	// (traffic mode, entitlement changed): seconds accrued under
	// another mode are never retro-billed if the user later returns
	// to a time plan.
	row.BilledMin = newBilled
	if d.Seconds > row.ReportedSec {
		row.ReportedSec = d.Seconds
	}
	row.CreditedSec = credited
	if int(d.PeakConns) > row.PeakConns {
		row.PeakConns = int(d.PeakConns)
	}
	if int(d.Conns) > row.PeakConns {
		row.PeakConns = int(d.Conns)
	}
	row.LastSeq = d.Seq
	row.LastSeenAt = now
	if d.Closed {
		row.State = "closed"
		row.CloseReason = "disconnect"
		ended := collected
		row.EndedAt = &ended
	}
	if err := tx.Save(&row).Error; err != nil {
		return "", err
	}
	// Exhaustion (D6, plan A): stamp it in this transaction; the
	// caller republishes after commit so new sessions are refused.
	// The still-open session's later deltas keep folding — that tail
	// is the accepted allowance, never clawed back.
	if charge && u.GameExhaustedAt == nil && !u.GameUnlimited &&
		u.GameTimeLimitSec > 0 && u.GameTimeUsedSec >= u.GameTimeLimitSec {
		if err := tx.Model(&store.User{}).Where("id = ?", userID).
			Update("game_exhausted_at", now).Error; err != nil {
			return "", err
		}
		return userID, nil
	}
	return "", nil
}

// closeStaleGameSessions closes sessions the panel has stopped
// hearing about as agent_lost (D6's third closing rule: the agent
// process died or its queue is stuck; the new process meters under
// fresh session ids). The unreported tail is simply never billed —
// the credited amounts stand as folded, under-charge only. EndedAt
// is approximated as the last report plus one period.
func (s *Server) closeStaleGameSessions() {
	cutoff := time.Now().UTC().Add(-gameSessionLostAfter)
	var rows []store.GameSession
	if err := s.st.DB.Where("state = ? AND last_seen_at < ?", "open", cutoff).
		Order("last_seen_at").Limit(500).Find(&rows).Error; err != nil {
		s.log.Warn("game session sweep query failed", "err", err)
		return
	}
	for i := range rows {
		ended := rows[i].LastSeenAt.Add(gameSessionPeriod)
		res := s.st.DB.Model(&store.GameSession{}).
			Where("id = ? AND state = ?", rows[i].ID, "open").
			Updates(map[string]any{"state": "closed", "close_reason": "agent_lost", "ended_at": ended})
		if res.Error != nil {
			s.log.Warn("game session sweep close failed", "session", rows[i].ID, "err", res.Error)
		}
	}
}
