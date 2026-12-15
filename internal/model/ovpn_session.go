package model

// OVPNSession is one live OpenVPN client connection as reported by
// the node's openvpn adapter (management-interface status): the rich
// session row the panel's module page renders. It rides the existing
// OnlineIPs report (UserIPs.ovpn_sessions) from agent to panel —
// older agents leave it empty and the panel falls back to the
// IP-only session derivation.
type OVPNSession struct {
	UserID    string
	InboundID string // panel-side store Inbound ID of the daemon instance
	CN        string // certificate common name (= VPN username)
	VirtualIP string
	RealAddr  string // client source address as seen by the daemon, ip:port
	BytesIn   uint64 // bytes received from the client (user upload)
	BytesOut  uint64 // bytes sent to the client (user download)
	// ConnectedSince is the daemon-reported connect time as unix
	// seconds; 0 when the daemon's stamp could not be parsed.
	ConnectedSince int64
}
