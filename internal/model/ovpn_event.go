package model

import "time"

// OpenVPN connection / authentication event kinds, as recorded by
// the panel in store.OVPNEvent.
const (
	OVPNEventConnect    = "connect"
	OVPNEventDisconnect = "disconnect"
	OVPNEventAuthFailed = "auth_failed"
	// OVPNEventLocked records the moment the hook-side auth lockout
	// (ovpn-auth-batch2) engaged for a username: the triggering
	// failure reached the inbound's threshold, and LockedUntil
	// carries when the lock expires on the node.
	OVPNEventLocked = "locked"
)

// OVPNEvent is one connection or authentication event observed by a
// node's openvpn adapter for one daemon instance (inbound). Events
// are produced on the node — connect from the management feed's
// ESTABLISHED notification, disconnect from the daemon's
// client-disconnect hook log, auth_failed from the
// auth-user-pass-verify hook's failure log (the management
// interface carries neither of the latter two under Polaris's
// non-deferred auth setup; see the openvpn adapter's events.go) —
// and ride the agent's durable traffic queue
// (TrafficBatch.ovpn_events) to the panel, which stores them as
// audit history. UserID is the panel user the CN maps to on that
// node; it is empty for an auth_failed whose CN is not a served
// user (exactly the rows worth auditing), so CN is always carried
// verbatim.
type OVPNEvent struct {
	InboundID string // panel-side store Inbound ID of the daemon instance
	Kind      string // OVPNEventConnect / OVPNEventDisconnect / OVPNEventAuthFailed
	UserID    string // panel user id; "" when the CN is unknown to the node
	CN        string // certificate common name / attempted username
	RemoteIP  string // client source address as seen by the daemon (no port)
	VirtualIP string // tunnel address; "" for auth_failed
	BytesIn   uint64 // disconnect only: session totals at disconnect
	BytesOut  uint64
	// LockedUntil is set only on locked events: when the username's
	// hook-side lock expires on the node.
	LockedUntil time.Time
	At          time.Time // when the event happened on the node (UTC)
}
