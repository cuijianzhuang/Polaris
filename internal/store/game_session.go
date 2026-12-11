package store

import "time"

// GameSession is one billed game-acceleration session (design
// docs/design/game-acceleration.md §5 / D6): a "<user>#game"
// identity's continuous connected interval on one node, metered by
// the agent and folded by the panel. (NodeID, SessionID) is unique —
// the agent mints the session id, the panel accumulates against it
// idempotently.
type GameSession struct {
	ID        string `gorm:"primaryKey;size:64" json:"id"`
	SessionID string `gorm:"size:128;uniqueIndex:idx_game_session_node,priority:2" json:"sessionId"`
	NodeID    string `gorm:"size:64;uniqueIndex:idx_game_session_node,priority:1" json:"nodeId"`
	UserID    string `gorm:"size:64;index:idx_game_session_user,priority:1" json:"userId"`
	Identity  string `gorm:"size:128" json:"identity"`
	// StartedAt is the panel wall clock when the first delta for the
	// session was folded.
	StartedAt time.Time `json:"startedAt"`
	// LastSeenAt is when the panel last folded a delta for the
	// session; the agent_lost sweep judges staleness by it.
	LastSeenAt time.Time  `json:"lastSeenAt"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`
	// ReportedSec is the agent's cumulative claim; CreditedSec is
	// what the panel accepted after the wall-clock cap (D6: the two
	// differ exactly when the agent over-reports — the cap only ever
	// under-charges).
	ReportedSec int64 `json:"reportedSec"`
	CreditedSec int64 `json:"creditedSec"`
	// BilledMin is the minutes folded into the user's
	// game_time_used_sec so far: the running estimate while the
	// session is open, final (per-session ceiling) once it closes.
	BilledMin int64 `json:"billedMin"`
	PeakConns int   `json:"peakConns"`
	// LastSeq is the last applied per-session delta sequence; deltas
	// at or below it are replays or late arrivals and change nothing.
	LastSeq uint64 `json:"-"`
	// FirstCollectedAt anchors the wall-clock cap: the agent-side
	// collection time of the session's first delta. The cap is
	// computed from CollectedAt spans, never from arrival times, so a
	// delayed retransmission is not mis-capped.
	FirstCollectedAt time.Time `json:"-"`
	State            string    `gorm:"size:16;index:idx_game_session_user,priority:2" json:"state"` // open / closed
	CloseReason      string    `gorm:"size:16" json:"closeReason,omitempty"`                        // disconnect / agent_lost / admin
}
