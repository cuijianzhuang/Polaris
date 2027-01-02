package model

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// User is a panel user as seen by a core. ID doubles as the core-side
// email/name so traffic from every core maps back to the same person.
type User struct {
	ID       string `json:"id"`
	UUID     string `json:"uuid"`
	Password string `json:"password"`
	// VPN credentials (design vpn-protocols D3), populated only in the
	// user set of strongSwan inbounds: the user's VPN username and the
	// decrypted VPN password the adapter renders into EAP / CHAP secrets.
	VPNUsername string `json:"vpnUsername,omitempty"`
	VPNPassword string `json:"vpnPassword,omitempty"`
	// VPNTOTPSecret is the user's decrypted TOTP seed (base32),
	// populated only for OpenVPN certpass inbounds that require TOTP
	// and only for users who completed binding; the adapter renders
	// it into the node-local credentials file the verify helper
	// checks. Users without a bound seed are rendered with an
	// explicit unbound marker instead, so the helper refuses them.
	VPNTOTPSecret string `json:"ovpnTotpSecret,omitempty"`
	// OVPNModeOverride is the user's per-user OpenVPN auth mode
	// override (ovpn-auth-batch2): "" follows the inbound mode,
	// "certonly" / "certpass" override it for this user only (see
	// ProtocolSpec.EffectiveOVPNMode for the resolution and the
	// TOTP rule). Populated for OpenVPN inbounds.
	OVPNModeOverride string `json:"ovpnModeOverride,omitempty"`
	// VPNStaticIP pins the client's tunnel address on VPN inbounds
	// with static allocation enabled (allocated by the panel): an
	// OpenVPN device entry carries its OVPNStaticIP address, a
	// WireGuard device entry its WGStaticIP address.
	VPNStaticIP string `json:"vpnStaticIp,omitempty"`
	// WireGuard device identity (design wireguard-mesh §3/§4),
	// populated only on WireGuard inbounds: one spec entry per live
	// device key of the user. WGPubKey is the peer's identity key;
	// WGPresharedKey is the decrypted per-device PSK the adapter
	// configures on the peer (it never appears outside a spec);
	// WGSubnets are the LAN subnets the device announces into the
	// mesh, rendered into the peer's AllowedIPs next to its pinned
	// /32 (VPNStaticIP).
	WGPubKey       string   `json:"wgPubKey,omitempty"`
	WGPresharedKey string   `json:"wgPsk,omitempty"`
	WGSubnets      []string `json:"wgSubnets,omitempty"`
	// WGGroup is the name of the inbound's WireGuard group this
	// user belongs to (design wireguard-mesh §4.3, batch 3),
	// resolved by the panel from the inbound's WGGroupRules: the
	// adapter's graded FORWARD policy keys on it. "" means the user
	// is in no group; under graded enforcement they then form a
	// singleton group of their own devices. Only populated when the
	// inbound defines groups.
	WGGroup string `json:"wgGroup,omitempty"`
	// OVPNSubnets are the LAN subnets behind this user's client that
	// the user announces into the tunnel (ccd iroute + server route).
	// OVPNPushRoutes / OVPNPushDNS are per-user push options rendered
	// into the same ccd entry. All three are panel-validated (CIDR /
	// IP syntax, no overlap with the pool or other users' subnets).
	OVPNSubnets    []string `json:"ovpnSubnets,omitempty"`
	OVPNPushRoutes []string `json:"ovpnPushRoutes,omitempty"`
	OVPNPushDNS    []string `json:"ovpnPushDns,omitempty"`
	// OVPNGroups are the names of the panel user groups this user
	// belongs to, populated only for OpenVPN inbounds: the adapter's
	// inter-client grading ("group") and directional group rules key
	// on them. A user in no group is groupless and, under graded
	// enforcement, reaches no other client.
	OVPNGroups []string `json:"ovpnGroups,omitempty"`
	// SSSeed is a per-user random secret; SS 2022 PSKs are derived from it so
	// that every cipher gets a key of the right length.
	SSSeed string `json:"ssSeed,omitempty"`
	Level  int    `json:"level,omitempty"`
}

// SSKey derives the user's Shadowsocks key for the given method. 2022 ciphers
// need a base64 PSK of exactly the cipher's key length; legacy ciphers take the
// password.
func (u User) SSKey(method string) string {
	n := SS2022KeyLen(method)
	if n == 0 {
		return u.Password
	}
	m := hmac.New(sha256.New, []byte(u.SSSeed))
	m.Write([]byte(method))
	return base64.StdEncoding.EncodeToString(m.Sum(nil)[:n])
}

// SS2022KeyLen returns the PSK length for a 2022 cipher, or 0 for others.
func SS2022KeyLen(method string) int {
	switch method {
	case "2022-blake3-aes-128-gcm":
		return 16
	case "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305":
		return 32
	}
	return 0
}

// CoreSpec says which core (and version) should run on a node.
type CoreSpec struct {
	Type    CoreType `json:"type"`
	Version string   `json:"version"`
	SHA256  string   `json:"sha256,omitempty"` // expected archive digest, if known
	// PrevVersion is the version the panel would roll back to. The
	// agent's retention cleanup keeps it (plus Version) and deletes
	// older installed version directories. Older agents ignore the
	// unknown JSON field.
	PrevVersion string `json:"prevVersion,omitempty"`
}

// Forwarding engines.
const (
	EngineRealm = "" // realm (the forwarder core)
	EngineGost  = "gost"
)

// GostForwards / RealmForwards split a spec's forwards by engine.
func (s *NodeSpec) GostForwards() []ForwardRule  { return s.forwardsBy(true) }
func (s *NodeSpec) RealmForwards() []ForwardRule { return s.forwardsBy(false) }

func (s *NodeSpec) forwardsBy(gost bool) []ForwardRule {
	var out []ForwardRule
	for _, f := range s.Forwards {
		if (f.Engine == EngineGost) == gost {
			out = append(out, f)
		}
	}
	return out
}

// ListenNetwork is what the rule's listening socket uses: a GOST tunnel end
// over QUIC / KCP listens on UDP whatever it carries, a relay tunnel end
// over a stream transport on TCP.
func (f *ForwardRule) ListenNetwork() string {
	if f.Engine == EngineGost && f.TunnelRole == "server" {
		if f.TunnelType == "quic" || f.TunnelType == "kcp" {
			return "udp"
		}
		return "tcp"
	}
	if f.Network == "" {
		return "tcp"
	}
	return f.Network
}

// ForwardRule is an L4 port forward run by realm (the forwarder core) or GOST.
type ForwardRule struct {
	Tag      string `json:"tag"`
	Engine   string `json:"engine,omitempty"`   // "" (realm) / gost
	ListenIP string `json:"listenIp,omitempty"` // "" = all addresses
	Listen   int    `json:"listen"`
	Network  string `json:"network"` // tcp / udp / tcp,udp
	Target   string `json:"target"`  // host:port
	// ExtraTargets are further remotes; Balance spreads connections over all
	// of them ("roundrobin" / "iphash", Weights one per remote, Target first).
	ExtraTargets []string `json:"extraTargets,omitempty"`
	Balance      string   `json:"balance,omitempty"`
	Weights      []int    `json:"weights,omitempty"`
	Through      string   `json:"through,omitempty"` // outgoing source IP
	// realm transports between a relay and a landing realm, e.g.
	// "ws;host=a;path=/x;tls;sni=a;insecure" / "ws;host=a;path=/x;tls;servername=a".
	ListenTransport string `json:"listenTransport,omitempty"`
	RemoteTransport string `json:"remoteTransport,omitempty"`
	SendProxy       int    `json:"sendProxy,omitempty"` // PROXY protocol version sent to the remote (0 = off)
	AcceptProxy     bool   `json:"acceptProxy,omitempty"`

	// GOST: native failover, relay tunnels (TunnelRole client / server over
	// TunnelType ws / wss / tls / mwss / mtls / kcp / quic / grpc, with an
	// optional relay password) and limits (KB/s, concurrent connections).
	Failover   bool   `json:"failover,omitempty"`
	TunnelRole string `json:"tunnelRole,omitempty"`
	TunnelType string `json:"tunnelType,omitempty"`
	TunnelHost string `json:"tunnelHost,omitempty"`
	TunnelPath string `json:"tunnelPath,omitempty"`
	TunnelSNI  string `json:"tunnelSni,omitempty"`
	TunnelAuth string `json:"tunnelAuth,omitempty"`
	RateIn     int    `json:"rateIn,omitempty"`
	RateOut    int    `json:"rateOut,omitempty"`
	MaxConns   int    `json:"maxConns,omitempty"`
}

// FrontRule makes the node's Caddy terminate TLS for Domain on Port and
// reverse-proxy Path to a loopback inbound (CDN inbounds sharing 443).
type FrontRule struct {
	Domain   string    `json:"domain"`
	Port     int       `json:"port"`
	Path     string    `json:"path"`     // ws / httpupgrade / xhttp path, or "/<serviceName>" for gRPC
	Upstream string    `json:"upstream"` // 127.0.0.1:port
	H2C      bool      `json:"h2c"`      // gRPC / xhttp upstreams speak h2c
	CertPEM  string    `json:"certPem"`
	KeyPEM   string    `json:"keyPem"`
	Inbound  string    `json:"inbound"`
	Kind     Transport `json:"kind"`
}

// NodeSpec is the complete desired state of one node at one revision. The
// panel stores every revision; the agent converges the host onto it.
type NodeSpec struct {
	NodeID      string        `json:"nodeId"`
	Rev         int64         `json:"rev"`
	DefaultCore CoreType      `json:"defaultCore"`
	Cores       []CoreSpec    `json:"cores"`
	Inbounds    []Inbound     `json:"inbounds"`
	Outbounds   []Outbound    `json:"outbounds,omitempty"`
	Routes      []RouteRule   `json:"routes,omitempty"`
	Forwards    []ForwardRule `json:"forwards,omitempty"`
	Websites    []WebsiteSpec `json:"websites,omitempty"`
	Fronts      []FrontRule   `json:"fronts,omitempty"`
	Muxes       []MuxSpec     `json:"muxes,omitempty"`
	// Unlock, when set, turns this node into a DNS-unlock backend
	// (SNI egress + steering resolver). Nil = not a backend.
	Unlock  *UnlockBackendSpec `json:"unlock,omitempty"`
	Tunnels []TunnelSpec       `json:"tunnels,omitempty"`
	// Supplied only over the authenticated node channel, never serialized.
	TunnelCredentials map[string]json.RawMessage `json:"-"`
	// IPLimits maps user id -> max concurrent source IPs (0 = unlimited);
	// the agent uses it to raise alerts.
	IPLimits map[string]int `json:"ipLimits,omitempty"`
	// AutoFirewall lets the agent open the spec's ports in the host
	// firewall (ufw / firewalld / iptables) and close them again.
	AutoFirewall bool `json:"autoFirewall,omitempty"`
	// XrayAccessLog is the per-node opt-in (default off) for xray
	// access-log destination-shape collection: the xray renderer adds
	// an access log path and the agent tails it into DestStats buckets.
	// Off means no access key in the config, no file, no tailing.
	XrayAccessLog bool `json:"xrayAccessLog,omitempty"`
	// AccessRules are mandatory source restrictions, independent of port opening.
	AccessRules []AccessRule `json:"accessRules,omitempty"`
	// SpeedLimits caps the bandwidth of inbound ports with tc on the node;
	// everyone on the port shares the cap.
	SpeedLimits []SpeedLimit `json:"speedLimits,omitempty"`
	// UserLimits caps single users' bandwidth on this node. Cores hand a
	// limited user's traffic to the agent's limiter, which shapes it and
	// passes it back to the core's routing.
	UserLimits []UserLimit `json:"userLimits,omitempty"`
	// Geodata makes Xray download its .dat files on a schedule and reload
	// them without a restart (Xray 26.4.25+).
	Geodata *GeodataSpec `json:"geodata,omitempty"`
	// DNS is the cores' resolver configuration (nil = core defaults).
	DNS       *DNSSpec  `json:"dns,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

const RelayAccessFeature = "relay-access-v1"

type AccessRule struct {
	Protocol string   `json:"protocol"`
	Port     int      `json:"port"`
	Sources  []string `json:"sources"` // canonical CIDRs; empty denies external access
}

// SpeedLimit is one port's bandwidth cap, each direction.
type SpeedLimit struct {
	Tag     string `json:"tag"`
	Port    int    `json:"port"`
	Network string `json:"network"` // "tcp", "udp" or "tcp,udp"
	Mbps    int    `json:"mbps"`
}

// UserLimit is one user's bandwidth on a node, kbit/s per direction
// (0 = that direction unlimited).
type UserLimit struct {
	User     string `json:"user"`
	UpKbps   int    `json:"upKbps,omitempty"`
	DownKbps int    `json:"downKbps,omitempty"`
}

// Limiter wiring shared by the agent and the core renderers.
const (
	// LimitAlias marks the account a limited user's traffic carries when it
	// comes back from the limiter ("<user>#lim"): rules naming the user also
	// name the alias, and traffic counters ignore it.
	LimitAlias = "#lim"
	// LimitInbound is the tag of the core inbound the limiter feeds back into.
	LimitInbound = "polaris-limit-in"
	// LimitOutboundPrefix starts the tags of the per-user limiter outbounds.
	LimitOutboundPrefix = "polaris-lim-"
)

// LimitWire is how one core reaches the limiter and back.
type LimitWire struct {
	ReentryProtocol string // socks (legacy) or vless (identity-preserving TCP/UDP)
	Contexts        bool   // limiter understands inbound-scoped user identities
	Limiter         string // agent limiter, 127.0.0.1:port (SOCKS5)
	Reentry         string // the core's inbound for limited traffic, 127.0.0.1:port
	Secret          string // SOCKS5 password on both hops
}

// LimitedUsers returns the ids in UserLimits that the given users include.
func (s *NodeSpec) LimitedUsers(users []User) []string {
	if len(s.UserLimits) == 0 {
		return nil
	}
	lim := map[string]bool{}
	for _, l := range s.UserLimits {
		lim[l.User] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, u := range users {
		if lim[u.ID] && !seen[u.ID] {
			seen[u.ID] = true
			out = append(out, u.ID)
		}
	}
	sort.Strings(out)
	return out
}

// WithLimitAliases adds "<id>#lim" for every limited id in a rule's user
// list, so the rule still matches after the traffic returns from the limiter.
func (s *NodeSpec) WithLimitAliases(users []string) []string {
	if len(s.UserLimits) == 0 || len(users) == 0 {
		return users
	}
	lim := map[string]bool{}
	for _, l := range s.UserLimits {
		lim[l.User] = true
	}
	out := append([]string(nil), users...)
	for _, u := range users {
		if lim[u] {
			out = append(out, u+LimitAlias)
		}
	}
	return out
}

// IsLimiterCounter reports traffic counters that belong to the limiter
// detour (alias users, the re-entry inbound, limiter outbounds); counting
// them would count limited users twice.
func IsLimiterCounter(key string) bool {
	return strings.HasSuffix(key, LimitAlias) || key == "inbound>>>"+LimitInbound ||
		strings.HasPrefix(key, "outbound>>>"+LimitOutboundPrefix)
}

// GeodataSpec is Xray's "geodata" block.
type GeodataSpec struct {
	Cron     string     `json:"cron"`
	Outbound string     `json:"outbound,omitempty"` // download through this outbound tag
	Assets   []GeoAsset `json:"assets"`
}

// GeoAsset is one .dat file and where to fetch it (https only).
type GeoAsset struct {
	URL  string `json:"url"`
	File string `json:"file"`
}

// StandardGeoAssets are the commonly used rule sets.
var StandardGeoAssets = []GeoAsset{
	{URL: "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat", File: "geoip.dat"},
	{URL: "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat", File: "geosite.dat"},
}

// InboundsFor returns the enabled inbounds hosted by the given core.
func (s *NodeSpec) InboundsFor(c CoreType) []Inbound {
	var out []Inbound
	for _, in := range s.Inbounds {
		if in.Core == c && in.Enabled {
			out = append(out, in)
		}
	}
	return out
}

// HasCore reports whether the spec asks for the given core.
func (s *NodeSpec) HasCore(c CoreType) bool {
	for _, cs := range s.Cores {
		if cs.Type == c {
			return true
		}
	}
	return false
}

// TrafficDelta is a traffic increment for one user since the last collection.
// InboundID attributes the delta to one inbound on the reporting node
// when the metering core is per-inbound (OpenVPN: one daemon per
// inbound); other cores leave it empty (unattributed).
type TrafficDelta struct {
	UserID    string `json:"userId"`
	InboundID string `json:"inboundId,omitempty"`
	Up        int64  `json:"up"`
	Down      int64  `json:"down"`
}

// DestHourStat is one user's destination-shape aggregate for one finished
// UTC hour, produced on the node by a core adapter that can see
// connections (batch 1: mihomo). Counts only: raw destinations never
// leave the node. DistinctDstIPs is a lower bound when Saturated (the
// agent-side dedup set hit its cap), and sampled sources may miss
// short-lived connections entirely, so every count is a floor, never an
// exact figure.
type DestHourStat struct {
	UserID         string `json:"userId"`
	HourStart      int64  `json:"hourStart"` // unix seconds, UTC hour boundary
	DistinctDstIPs int64  `json:"distinctDstIps"`
	Connections    int64  `json:"connections"`
	UDPConnections int64  `json:"udpConnections"`
	Saturated      bool   `json:"saturated"`
	// Approx marks buckets whose user attribution is approximate
	// (batch 2: sing-box source-IP ownership). Evidence only; the panel
	// names the weaker source in its alert text.
	Approx bool `json:"approx,omitempty"`
}

// MergeDeltas sums deltas per user and inbound attribution: the same
// user metered on two inbounds keeps two deltas, so the panel can book
// the inbound dimension separately.
func MergeDeltas(ds ...[]TrafficDelta) []TrafficDelta {
	type key struct{ user, inbound string }
	m := map[key]*TrafficDelta{}
	for _, d := range ds {
		for _, t := range d {
			if t.Up == 0 && t.Down == 0 {
				continue
			}
			k := key{t.UserID, t.InboundID}
			cur, ok := m[k]
			if !ok {
				cur = &TrafficDelta{UserID: t.UserID, InboundID: t.InboundID}
				m[k] = cur
			}
			cur.Up += t.Up
			cur.Down += t.Down
		}
	}
	out := make([]TrafficDelta, 0, len(m))
	for _, v := range m {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UserID != out[j].UserID {
			return out[i].UserID < out[j].UserID
		}
		return out[i].InboundID < out[j].InboundID
	})
	return out
}

// CoreStatus is the health snapshot of one core process.
type CoreStatus struct {
	Type      CoreType  `json:"type"`
	Version   string    `json:"version"`
	Running   bool      `json:"running"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	Error     string    `json:"error,omitempty"`
	Inbounds  int       `json:"inbounds"`
}

// Clone deep-copies a spec via JSON.
func (s *NodeSpec) Clone() *NodeSpec {
	b, _ := json.Marshal(s)
	var out NodeSpec
	_ = json.Unmarshal(b, &out)
	return &out
}
