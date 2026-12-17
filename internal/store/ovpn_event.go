package store

import "time"

// OVPNEvent is one OpenVPN connection / authentication event as
// reported by a node's openvpn adapter and stored by the panel
// (connect / disconnect / auth_failed history for the /openvpn
// module page). It is structured audit data — who connected, from
// where, when, and how the session ended — so the daily cleanup
// keeps it for 30 days (see panel cleanup), unlike the daemons'
// raw log files, which rotate after 7 days: the troubleshooting
// questions this table answers (was that login failure mine? who
// used this account last month?) routinely reach back further
// than a week, and the rows are small and bounded.
//
// The table is append-only and purely additive (HA migrations only
// ever add tables/columns). UserID is empty when the event's CN is
// not a panel user of the reporting node — auth_failed rows for
// unknown or mistyped usernames are the point of the audit, so the
// attempted CN is always stored verbatim in CN.
type OVPNEvent struct {
	ID        string `gorm:"primaryKey;size:32" json:"id"`
	NodeID    string `gorm:"size:32;index:idx_ovpn_event_node,priority:1" json:"nodeId"`
	InboundID string `gorm:"size:32;index" json:"inboundId"`
	UserID    string `gorm:"size:32;index:idx_ovpn_event_user,priority:1" json:"userId"`
	CN        string `gorm:"size:128" json:"cn"`
	Kind      string `gorm:"size:16;index" json:"kind"` // connect | disconnect | auth_failed | locked
	RemoteIP  string `gorm:"size:64" json:"remoteIp"`
	VirtualIP string `gorm:"size:64" json:"virtualIp"`
	BytesIn   int64  `gorm:"not null;default:0" json:"bytesIn"`  // disconnect only
	BytesOut  int64  `gorm:"not null;default:0" json:"bytesOut"` // disconnect only
	// LockedUntil is set only on locked events (ovpn-auth-batch2):
	// when the username's hook-side auth lock expires on the node.
	LockedUntil time.Time `json:"lockedUntil,omitempty"`
	At          time.Time `gorm:"index:idx_ovpn_event_user,priority:2;index:idx_ovpn_event_node,priority:2" json:"at"`
	CreatedAt   time.Time `json:"createdAt"`
}
