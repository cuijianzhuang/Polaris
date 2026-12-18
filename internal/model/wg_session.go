package model

// WGSession is one WireGuard peer with a recent handshake as
// reported by the node's wireguard adapter (kernel peer table):
// the session row the panel's WireGuard module page renders. It
// rides the existing OnlineIPs report (UserIPs.wg_sessions) from
// agent to panel — older agents leave it empty and the panel
// simply has no WireGuard session rows for that node. The peer's
// public key is the device identity: the panel attributes the row
// to a device by exact lookup in the key table, never by parsing.
type WGSession struct {
	UserID    string
	InboundID string // panel-side store Inbound ID of the wg interface
	PubKey    string // peer public key (device identity)
	VirtualIP string // the peer's pinned tunnel address
	Endpoint  string // client source address as seen by the kernel, ip:port
	BytesIn   uint64 // bytes received from the peer (user upload)
	BytesOut  uint64 // bytes sent to the peer (user download)
	// LastHandshake is the peer's latest WireGuard handshake as
	// unix seconds; the panel treats a peer as online only while
	// the handshake is recent (design wireguard-mesh §5).
	LastHandshake int64
}
