// Package model holds Polaris' unified, core-agnostic data model. The panel
// only ever reasons about these types; every core adapter translates them into
// its own native configuration.
package model

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
)

// CoreType identifies a proxy core implementation.
type CoreType string

const (
	CoreXray        CoreType = "xray"
	CoreSingbox     CoreType = "singbox"
	CoreMihomo      CoreType = "mihomo"
	CoreHysteria    CoreType = "hysteria"
	CoreForwarder   CoreType = "forwarder" // L4 port forwarder (nftables / realm)
	CoreCaddy       CoreType = "caddy"     // TLS front for CDN inbounds sharing one port
	CoreCloudflared CoreType = "cloudflared"
	CoreGost        CoreType = "gost"       // GOST v3 port forwarder
	CoreStrongswan  CoreType = "strongswan" // IKEv2 / L2TP remote-access VPN (design vpn-protocols)
	CoreOpenVPN     CoreType = "openvpn"    // OpenVPN remote-access VPN (design openvpn-module)
	CoreWireGuard   CoreType = "wireguard"  // WireGuard mesh VPN (design wireguard-mesh)
	CoreAuto        CoreType = "auto"       // templates only: pick by capability
)

// Protocol is the inbound proxy protocol.
type Protocol string

const (
	ProtoVLESS       Protocol = "vless"
	ProtoVMess       Protocol = "vmess"
	ProtoTrojan      Protocol = "trojan"
	ProtoShadowsocks Protocol = "shadowsocks"
	ProtoHysteria2   Protocol = "hysteria2"
	ProtoTUIC        Protocol = "tuic"
	ProtoAnyTLS      Protocol = "anytls"
	ProtoSnell       Protocol = "snell"
	ProtoShadowTLS   Protocol = "shadowtls"
	ProtoNaive       Protocol = "naive"
	ProtoSOCKS       Protocol = "socks"
	ProtoHTTP        Protocol = "http"
	// Remote-access VPN protocols served by the strongSwan core. They are
	// deliberately absent from AllProtocols: they are not subscription
	// protocols and only appear where the strongSwan core is offered.
	ProtoIKEv2   Protocol = "ikev2"
	ProtoL2TP    Protocol = "l2tp"
	ProtoIPSec   Protocol = "ipsec" // IKEv1 + XAUTH remote access (Cisco style)
	ProtoOpenVPN Protocol = "openvpn"
	// ProtoWireGuard is served by its own core (CoreWireGuard), not
	// strongSwan; like the other VPN protocols it is absent from
	// AllProtocols (not a subscription protocol).
	ProtoWireGuard Protocol = "wireguard"
)

// AllProtocols lists every subscription protocol known to the model, in
// display order. The remote-access VPN protocols are deliberately absent
// (see above) but are still valid inbound protocols: knownProtocols is
// the full set Validate accepts.
var AllProtocols = []Protocol{
	ProtoVLESS, ProtoVMess, ProtoTrojan, ProtoShadowsocks, ProtoHysteria2,
	ProtoTUIC, ProtoAnyTLS, ProtoSnell, ProtoShadowTLS, ProtoNaive, ProtoSOCKS, ProtoHTTP,
}

var knownProtocols = append(slices.Clone(AllProtocols),
	ProtoIKEv2, ProtoL2TP, ProtoIPSec, ProtoOpenVPN, ProtoWireGuard)

// Transport is the stream transport below the protocol.
type Transport string

const (
	TransTCP         Transport = "tcp"
	TransWS          Transport = "ws"
	TransGRPC        Transport = "grpc"
	TransHTTPUpgrade Transport = "httpupgrade"
	TransXHTTP       Transport = "xhttp"
	TransKCP         Transport = "kcp"
	TransQUIC        Transport = "quic"
	// TransUDP is the fixed transport of the VPN protocols; it is not part
	// of AllTransports (no free choice in the inbound form).
	TransUDP Transport = "udp"
)

var AllTransports = []Transport{TransTCP, TransWS, TransGRPC, TransHTTPUpgrade, TransXHTTP, TransKCP, TransQUIC}

// Security is the transport security layer.
type Security string

const (
	SecNone    Security = "none"
	SecTLS     Security = "tls"
	SecReality Security = "reality"
)

var AllSecurities = []Security{SecNone, SecTLS, SecReality}

// ProtocolSpec carries protocol-level settings. Only the fields relevant to
// Type are used.
type ProtocolSpec struct {
	Type Protocol `json:"type"`

	Flow string `json:"flow,omitempty"` // vless: "xtls-rprx-vision"
	// VisionUDP443 opts Xray share-link clients into relaying UDP/443.
	// It is a subscription preference; server-side Flow stays ordinary Vision.
	VisionUDP443 bool `json:"visionUDP443,omitempty"`

	// VLESS Encryption (xray): the server's "decryption" (secret, sealed at
	// rest) and the matching client "encryption", e.g.
	// "mlkem768x25519plus.native.0rtt.<key>". Empty means "none".
	Decryption string `json:"decryption,omitempty"`
	Encryption string `json:"encryption,omitempty"`
	// TestSeed tunes Vision padding (xray "testseed", four numbers).
	TestSeed []int `json:"testSeed,omitempty"`

	Method       string `json:"method,omitempty"`    // shadowsocks cipher, e.g. 2022-blake3-aes-128-gcm
	ServerKey    string `json:"serverKey,omitempty"` // shadowsocks 2022 / Snell server PSK (encrypted at rest)
	SnellAuth    string `json:"snellAuth,omitempty"` // empty/userkey or psk (dedicated user/port)
	SnellUserID  string `json:"snellUserId,omitempty"`
	SnellVersion int    `json:"snellVersion,omitempty"` // server version 5 (v4 wire) or 6
	SnellMode    string `json:"snellMode,omitempty"`    // v6: default / unshaped / unsafe-raw
	SnellObfs    string `json:"snellObfs,omitempty"`    // v5: none / http

	CongestionControl string `json:"congestionControl,omitempty"` // tuic: bbr / cubic / new_reno

	UpMbps       int    `json:"upMbps,omitempty"` // hysteria2 bandwidth hints
	DownMbps     int    `json:"downMbps,omitempty"`
	Obfs         string `json:"obfs,omitempty"` // hysteria2: "salamander"
	ObfsPassword string `json:"obfsPassword,omitempty"`

	HandshakeServer string `json:"handshakeServer,omitempty"` // shadowtls: host:port of the real TLS server
	Detour          string `json:"detour,omitempty"`          // shadowtls: tag of the inner inbound

	// VPN protocols (strongSwan core, design vpn-protocols D4/D5):
	// virtual-IP pools handed to clients, DNS pushed to clients, the
	// node-level L2TP IPsec PSK (sealed at rest) and whether the IKEv2
	// server certificate is panel-self-signed (IP SAN) instead of an
	// ACME certificate referenced by Security.CertificateID.
	VPNPoolV4     string   `json:"vpnPoolV4,omitempty"`
	VPNPoolV6     string   `json:"vpnPoolV6,omitempty"`
	VPNDNS        []string `json:"vpnDns,omitempty"`
	VPNPSK        string   `json:"vpnPsk,omitempty"` // sealed at rest
	VPNSelfSigned bool     `json:"vpnSelfSigned,omitempty"`
	// VPNGroup is the IKEv1 XAUTH group name: when set, the IPsec
	// inbound negotiates in aggressive mode with the group as its IKE
	// identity (what iOS's built-in "IPSec" client expects); empty
	// means main mode.
	VPNGroup string `json:"vpnGroup,omitempty"`

	// OpenVPN inbound fields (design openvpn-module §6). OVPNMode is
	// "cert" (batch 1) or "certpass" (batch 2); the tls-crypt-v2 server
	// key is generated by the panel at inbound creation and sealed at
	// rest like VPNPSK.
	OVPNMode       string `json:"ovpnMode,omitempty"`
	OVPNRedirectGW bool   `json:"ovpnRedirectGw,omitempty"`
	// OVPNClientToClient renders client-to-client: clients on this
	// inbound can reach each other (and each other's announced
	// subnets) through the server instead of only reaching the
	// server side. Default off.
	OVPNClientToClient bool     `json:"ovpnClientToClient,omitempty"`
	OVPNRoutes         []string `json:"ovpnRoutes,omitempty"`
	// OVPNBlockHostAccess closes the gateway host's own services to
	// VPN clients. Default (false) preserves the historical
	// behaviour: pool traffic addressed to a host-local address is
	// governed only by the host's own INPUT policy, and on a stock
	// node that means reachable. When true, the adapter renders an
	// INPUT DROP for pool sources, so clients cannot reach any
	// service on the host itself (its tunnel gateway address or any
	// public / LAN address) — the daemon's own listen port is
	// unaffected, since clients reach it from their real address,
	// outside the tunnel. Client-to-client traffic and pushed
	// routes are not affected.
	OVPNBlockHostAccess bool `json:"ovpnBlockHostAccess,omitempty"`
	// OVPNInterClient grades client-to-client reachability above
	// the legacy boolean: "" follows OVPNClientToClient (true =
	// "all", false = "off"), "off" forbids inter-client traffic,
	// "group" allows it only between clients whose users share a
	// panel user group, "all" allows it between every client. A
	// non-empty value wins over the boolean. See
	// EffectiveOVPNInterClient. The "group" grade (and any
	// OVPNGroupRules) are enforced with iptables FORWARD rules keyed
	// on clients' pinned tunnel addresses, so they strictly apply
	// only to users with a static IP (OVPNStaticIP); dynamic-pool
	// clients fall back to no inter-client access whenever iptables
	// enforcement is active.
	OVPNInterClient string `json:"ovpnInterClient,omitempty"`
	// OVPNGroupRules are directional inter-group allowances, by
	// panel user-group name: {From: "a", To: "b"} lets group a's
	// clients reach group b's clients (and their announced subnets),
	// not the reverse. When the list is non-empty, inter-group
	// traffic is denied except along listed directions; intra-group
	// traffic still follows OVPNInterClient's grade. With no rules,
	// everything follows the grade alone.
	OVPNGroupRules []OVPNGroupRule `json:"ovpnGroupRules,omitempty"`
	// OVPNDMZUser names the DMZ client (by VPN username, the same
	// identity the CCD entries and users.txt use): forwarded traffic
	// arriving from outside the pool and destined to a pool address
	// that no static-IP client owns is DNAT'd to this client, which
	// becomes the pool's exposed host. Requires OVPNStaticIP and a
	// pinned address for that user; the panel validates both at save
	// time and resolves the address into OVPNDMZIP when building the
	// node spec.
	OVPNDMZUser string `json:"ovpnDmzUser,omitempty"`
	// OVPNDMZIP is the panel-resolved tunnel address of OVPNDMZUser.
	// Spec-only material like Security.CertPEM: never accepted from
	// an admin payload (the panel strips / overwrites it on save and
	// when building a spec).
	OVPNDMZIP string `json:"ovpnDmzIp,omitempty"`
	// OVPNMultiRemote opts the client profile into multi-remote
	// failover: after the primary remote (this inbound's node host
	// and port) the profile lists OVPNBackupRemotes in order, and
	// the client falls through them when a connect attempt fails.
	// Backup entries are explicit "host:port" strings configured by
	// the admin on this inbound (they are NOT collected from other
	// inbounds: a user's certificate and its tls-crypt-v2 client key
	// are bound to this inbound's server key, so another inbound
	// would reject the profile anyway). All backups share the
	// inbound's protocol — the profile's single proto line is
	// global — so a backup must serve the same TCP/UDP flavour.
	OVPNMultiRemote bool `json:"ovpnMultiRemote,omitempty"`
	// OVPNBackupRemotes are "host:port" entries written as extra
	// remote lines after the primary remote, in list order. Only
	// used when OVPNMultiRemote is on.
	OVPNBackupRemotes []string `json:"ovpnBackupRemotes,omitempty"`
	// OVPNRemoteRandom writes remote-random into the profile (only
	// together with OVPNMultiRemote): the client shuffles the
	// remote list on each connect instead of trying in order.
	OVPNRemoteRandom bool `json:"ovpnRemoteRandom,omitempty"`
	OVPNMaxClients   int  `json:"ovpnMaxClients,omitempty"`
	OVPNStaticIP     bool `json:"ovpnStaticIp,omitempty"`
	// OVPNTOTPRequired makes certificate+password authentication on
	// this inbound demand a TOTP second factor (ovpn-totp): the
	// password field must carry password+6-digit code, and users who
	// have not bound a TOTP seed in the user center are refused.
	// Meaningful only with OVPNMode == "certpass"; default off.
	OVPNTOTPRequired bool `json:"ovpnTotpRequired,omitempty"`
	// OpenVPN auth lockout (ovpn-auth-batch2): failed password
	// attempts on the node's verify hook are counted per username;
	// reaching the threshold inside the window locks the username
	// for the lock duration (even the correct password is refused
	// while locked). All three are pointers so "unset" (nil) is
	// distinguishable from an explicit value: nil takes the
	// defaults (5 attempts / 10 min window / 15 min lock), an
	// explicit threshold of 0 disables the lockout, and an explicit
	// 0 window or duration also falls back to the default. Negative
	// values are rejected at save time (see Validate). The lockout
	// lives entirely on the node (hook-side state file); it is NOT
	// the panel login ban and never touches any other auth path.
	OVPNLockoutThreshold *int   `json:"ovpnLockoutThreshold,omitempty"`
	OVPNLockoutWindowMin *int   `json:"ovpnLockoutWindowMin,omitempty"`
	OVPNLockoutMinutes   *int   `json:"ovpnLockoutMinutes,omitempty"`
	OVPNTLSServerKey     string `json:"ovpnTlsServerKey,omitempty"` // sealed at rest
	OVPNServerDirectives string `json:"ovpnServerDirectives,omitempty"`
	OVPNClientExtra      string `json:"ovpnClientExtra,omitempty"`
	// Render knobs (ovpn enhancement batch 2). Every field defaults
	// to its zero value, and the zero value renders byte-identically
	// to the pre-knob output.
	// OVPNLocal pins the address openvpn binds (server.conf `local`):
	// an IP literal or a hostname. Empty keeps the generic Listen
	// behaviour (an IP Listen is rendered as `local`, anything else
	// binds all interfaces).
	OVPNLocal string `json:"ovpnLocal,omitempty"`
	// OVPNDomain is pushed to clients as their connection-specific
	// DNS suffix (push "dhcp-option DOMAIN …"), alongside the
	// VPNDNS dhcp-option DNS pushes. Empty pushes nothing.
	OVPNDomain string `json:"ovpnDomain,omitempty"`
	// OVPNRenegSec sets the data-channel key renegotiation interval
	// in seconds (reneg-sec), rendered on BOTH the server and every
	// client profile — the two ends must agree for the knob to mean
	// anything. 0 renders nothing (OpenVPN's own default, 3600).
	OVPNRenegSec int `json:"ovpnRenegSec,omitempty"`
	// OVPNTunMTU sets the tunnel MTU (tun-mtu), rendered on BOTH
	// ends for the same reason as reneg-sec. 0 renders nothing
	// (OpenVPN's own default, 1500).
	OVPNTunMTU int `json:"ovpnTunMtu,omitempty"`
	// OVPNMSSFix overrides the UDP mssfix budget (serverMSSFix,
	// 1400) rendered for UDP inbounds. 0 keeps the built-in default.
	OVPNMSSFix int `json:"ovpnMssFix,omitempty"`
	// OVPNDCO enables the kernel data-channel offload (server.conf
	// `ovpn-dco`). Fail-closed: the panel only dispatches the
	// inbound to nodes whose agent advertises vpn-openvpn-dco-v1
	// (the ovpn_dco_v2 kernel module is loaded there), and save-time
	// validation rejects custom directives that would negotiate a
	// non-AEAD data cipher, which DCO cannot serve.
	OVPNDCO bool `json:"ovpnDco,omitempty"`

	// WireGuard mesh inbound fields (design wireguard-mesh §3.3/§4).
	// The address pool reuses VPNPoolV4 / VPNDNS above. The server
	// keypair is generated by the panel at inbound creation: the
	// public half is shown in the admin UI and rendered into client
	// configs; the private half is sealed at rest like VPNPSK and
	// never accepted from an admin payload after creation (edits
	// carry it over, see the panel's keepSecrets).
	WGServerPublicKey  string `json:"wgServerPublicKey,omitempty"`
	WGServerPrivateKey string `json:"wgServerPrivateKey,omitempty"` // sealed at rest
	// WGMTU is the wg interface MTU, rendered on the server
	// interface and into client configs (both ends must agree).
	// 0 takes the conservative default (EffectiveWGMTU, design §9:
	// PPPoE and dedicated-line encapsulation eat into the 1420
	// ecosystem default).
	WGMTU int `json:"wgMtu,omitempty"`
	// WGClientToClient allows peer-to-peer forwarding through the
	// server (design §4.3): off means the adapter's FORWARD policy
	// drops pool->pool traffic; on means peers (and their announced
	// subnets) can reach each other, graded by WGGroupRules when
	// those define groups.
	WGClientToClient bool `json:"wgClientToClient,omitempty"`
	// WGGroupRules grades client-to-client reachability when
	// WGClientToClient is on (design §4.3/§7, batch 3): named groups
	// of panel users plus undirected allow pairs between groups.
	// With groups defined, a device reaches only devices of its own
	// group (or of a group paired with its group in Allow); a user
	// in no group forms a singleton group of their own devices.
	// Nil (or no groups) keeps the plain boolean behaviour: every
	// peer reaches every peer. Enforced by the adapter's FORWARD
	// rules keyed on pinned tunnel addresses (every mesh device
	// owns one), with announced subnets following their gateway
	// device's group.
	WGGroupRules *WGGroupRules `json:"wgGroupRules,omitempty"`
	// WGRoutes are extra CIDRs pushed into every client config's
	// mesh-mode AllowedIPs (design §6): networks reachable through
	// this server beyond the pool and the announced device subnets.
	WGRoutes []string `json:"wgRoutes,omitempty"`
	// WGFullTunnel makes full-tunnel (AllowedIPs 0.0.0.0/0) the
	// default mode for configs downloaded from this inbound
	// (design §6); the downloader can still pick mesh mode per
	// download. Off (the default) defaults downloads to mesh mode.
	WGFullTunnel bool `json:"wgFullTunnel,omitempty"`
	// WGAllowDirect opens the inbound to peer-to-peer direct
	// connections between self-built-client devices (design
	// wireguard-p2p-client §8): while on, the control plane hands
	// entitled self-built clients each other's endpoint candidates
	// and pairwise PSKs so they can punch direct tunnels instead
	// of relaying through this inbound's node. Direct traffic
	// never touches a node and therefore CANNOT be metered into
	// the plan quota — that is the declared product trade-off of
	// turning this on. Off (the default) the control plane
	// distributes no endpoints at all and self-built clients
	// behave exactly like official ones (hub relay only).
	WGAllowDirect bool `json:"wgAllowDirect,omitempty"`

	UDP bool `json:"udp,omitempty"` // socks

	// Fallbacks route handshakes this inbound does not accept to other
	// inbounds (xray "fallbacks"), so several protocols share one TLS port.
	Fallbacks []Fallback `json:"fallbacks,omitempty"`
}

// OVPNGroupRule is one directional inter-group allowance on an
// OpenVPN inbound: clients of group From may reach clients of group
// To (and their announced subnets); the reverse is not implied.
// Groups are named by their panel user-group name.
type OVPNGroupRule struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// OpenVPN inter-client grades (OVPNInterClient).
const (
	OVPNInterOff   = "off"
	OVPNInterGroup = "group"
	OVPNInterAll   = "all"
)

// EffectiveOVPNInterClient normalises the inter-client grade: a
// non-empty OVPNInterClient wins; otherwise the legacy boolean maps
// true -> "all", false -> "off" (the historical semantics). Unknown
// grades fall back to the boolean mapping (save-time validation
// rejects them before they can persist).
func (p *ProtocolSpec) EffectiveOVPNInterClient() string {
	switch p.OVPNInterClient {
	case OVPNInterOff, OVPNInterGroup, OVPNInterAll:
		return p.OVPNInterClient
	}
	if p.OVPNClientToClient {
		return OVPNInterAll
	}
	return OVPNInterOff
}

// WGGroup is one named group of a WireGuard inbound's graded
// inter-client rules: a display name plus the panel user IDs that
// belong to it. Membership is a partition — a user sits in at most
// one group of an inbound (validated at save time).
type WGGroup struct {
	Name    string   `json:"name"`
	Members []string `json:"members,omitempty"`
}

// WGGroupAllow is one undirected inter-group allowance: devices of
// group A may reach devices of group B and vice versa. Intra-group
// reachability needs no entry (same group always reaches).
type WGGroupAllow struct {
	A string `json:"a"`
	B string `json:"b"`
}

// WGGroupRules is the graded inter-client rule set of a WireGuard
// inbound (see ProtocolSpec.WGGroupRules).
type WGGroupRules struct {
	Groups []WGGroup      `json:"groups,omitempty"`
	Allow  []WGGroupAllow `json:"allow,omitempty"`
}

// Validate checks the rule set's internal consistency: group names
// present and unique, members present, no user in two groups,
// allow pairs referencing defined groups, never a group paired
// with itself, no duplicate pair in either direction. Member user
// IDs are only checked for shape here; existence is the panel's
// save-time check (prepareWGPolicy), the same split OpenVPN uses
// for its group names.
func (r *WGGroupRules) Validate() error {
	if r == nil {
		return nil
	}
	known := map[string]bool{}
	memberOf := map[string]string{}
	for _, g := range r.Groups {
		name := strings.TrimSpace(g.Name)
		if name == "" {
			return fmt.Errorf("wireguard group name must not be empty")
		}
		if known[name] {
			return fmt.Errorf("wireguard group %q is defined twice", name)
		}
		known[name] = true
		inGroup := map[string]bool{}
		for _, m := range g.Members {
			if strings.TrimSpace(m) == "" {
				return fmt.Errorf("wireguard group %q has an empty member", name)
			}
			if inGroup[m] {
				return fmt.Errorf("wireguard group %q lists member %q twice", name, m)
			}
			inGroup[m] = true
			if prev, dup := memberOf[m]; dup {
				return fmt.Errorf("wireguard user %q is in both group %q and group %q", m, prev, name)
			}
			memberOf[m] = name
		}
	}
	paired := map[string]bool{}
	for _, a := range r.Allow {
		x, y := strings.TrimSpace(a.A), strings.TrimSpace(a.B)
		if x == "" || y == "" {
			return fmt.Errorf("wireguard group allow pair needs both groups")
		}
		if !known[x] || !known[y] {
			return fmt.Errorf("wireguard group allow pair %q <-> %q references an undefined group", x, y)
		}
		if x == y {
			return fmt.Errorf("wireguard group allow pair %q <-> %q is intra-group; same-group traffic needs no rule", x, y)
		}
		key := x + "\x00" + y
		if x > y {
			key = y + "\x00" + x
		}
		if paired[key] {
			return fmt.Errorf("wireguard group allow pair %q <-> %q is listed twice", x, y)
		}
		paired[key] = true
	}
	return nil
}

// WGGroupsActive reports whether the inbound carries a graded
// rule set with at least one group defined. Only then does the
// adapter police peer-to-peer traffic per group; an empty rule set
// (or none) leaves the WGClientToClient boolean in charge.
func (p *ProtocolSpec) WGGroupsActive() bool {
	return p.WGGroupRules != nil && len(p.WGGroupRules.Groups) > 0
}

// WGGroupOf returns the name of the group containing userID, or ""
// when the user is in no group (or no rules are defined): under
// graded enforcement an ungrouped user forms a singleton group of
// their own devices.
func (p *ProtocolSpec) WGGroupOf(userID string) string {
	if p.WGGroupRules == nil {
		return ""
	}
	for _, g := range p.WGGroupRules.Groups {
		for _, m := range g.Members {
			if m == userID {
				return g.Name
			}
		}
	}
	return ""
}

// WGGroupPairReachable reports whether two users' devices may
// reach each other under the inbound's graded group matrix,
// mirroring the node renderer's label semantics exactly (see
// internal/core/wireguard/nat.go): a device's label is its group,
// or its owner when ungrouped; two devices reach each other when
// their labels match (same group, or the same ungrouped user) or
// an undirected allow pair joins their two groups. Callers gate on
// WGClientToClient and WGGroupsActive first — with no groups the
// boolean alone governs and this helper is not consulted.
func (p *ProtocolSpec) WGGroupPairReachable(userA, userB string) bool {
	ga, gb := p.WGGroupOf(userA), p.WGGroupOf(userB)
	if ga == "" || gb == "" {
		// An ungrouped label is the user themself: reachable only
		// when both ends are that same user's devices.
		return userA == userB
	}
	if ga == gb {
		return true
	}
	if p.WGGroupRules == nil {
		return false
	}
	for _, a := range p.WGGroupRules.Allow {
		if (a.A == ga && a.B == gb) || (a.A == gb && a.B == ga) {
			return true
		}
	}
	return false
}

// DefaultWGMTU is the WireGuard interface MTU used when an inbound
// does not pin one (design wireguard-mesh §9).
const DefaultWGMTU = 1280

// EffectiveWGMTU resolves the inbound's WG interface MTU: an unset
// (0) value takes DefaultWGMTU.
func (p *ProtocolSpec) EffectiveWGMTU() int {
	if p.WGMTU > 0 {
		return p.WGMTU
	}
	return DefaultWGMTU
}

// Fallback sends unmatched traffic on a VLESS / Trojan TCP + TLS / REALITY
// inbound to a child inbound, optionally matched by HTTP path or TLS ALPN.
type Fallback struct {
	InboundID string `json:"inboundId"`      // child inbound (panel side)
	Path      string `json:"path,omitempty"` // e.g. /ws
	ALPN      string `json:"alpn,omitempty"` // h2 / http/1.1
	Dest      string `json:"dest,omitempty"` // child address, resolved into the NodeSpec
	Xver      int    `json:"xver,omitempty"` // PROXY protocol version sent to the child
}

// Per-user OpenVPN authentication modes (ovpn-auth-batch2): a user
// may override the inbound's OVPNMode for their own connections.
// The override values stored on the user (store.User / model.User
// OVPNModeOverride) are "" (follow the inbound), OVPNModeCertOnly
// and OVPNModeCertPass; the effective modes computed by
// EffectiveOVPNMode use the same two strings.
const (
	OVPNModeCertOnly = "certonly"
	OVPNModeCertPass = "certpass"
)

// EffectiveOVPNMode resolves one user's authentication on this
// inbound: the inbound mode (OVPNMode "certpass", anything else is
// certificate-only) replaced by the user's override when set. It
// also reports whether TOTP applies to the user. TOTP rule (fixed
// product decision): when the inbound requires TOTP, a certonly
// override must NOT bypass it — the user is treated as
// certpass+TOTP (they must have bound a seed and append the code
// to their VPN password). TOTP applies whenever the inbound
// requires it and the user effectively authenticates with a
// password: a certpass inbound, or a certpass override on a
// certificate-only inbound.
func (p ProtocolSpec) EffectiveOVPNMode(override string) (mode string, totp bool) {
	mode = OVPNModeCertOnly
	if p.OVPNMode == OVPNModeCertPass {
		mode = OVPNModeCertPass
	}
	if override == OVPNModeCertOnly || override == OVPNModeCertPass {
		mode = override
	}
	totp = p.OVPNTOTPRequired && (p.OVPNMode == OVPNModeCertPass || override == OVPNModeCertPass)
	if totp && mode == OVPNModeCertOnly {
		mode = OVPNModeCertPass // TOTP required: certonly override does not apply
	}
	return mode, totp
}

// OpenVPN auth lockout defaults (ovpn-auth-batch2), applied when
// the inbound's pointer fields are unset (or explicitly 0 for the
// window / duration).
const (
	DefaultOVPNLockoutThreshold = 5
	DefaultOVPNLockoutWindowMin = 10
	DefaultOVPNLockoutMinutes   = 15
)

// OVPNLockout resolves the inbound's lockout parameters: threshold
// (attempts inside the window that trigger a lock; 0 = lockout
// disabled), window minutes and lock minutes.
func (p ProtocolSpec) OVPNLockout() (threshold, windowMin, lockMin int) {
	threshold = DefaultOVPNLockoutThreshold
	if p.OVPNLockoutThreshold != nil {
		threshold = *p.OVPNLockoutThreshold
	}
	windowMin = DefaultOVPNLockoutWindowMin
	if p.OVPNLockoutWindowMin != nil && *p.OVPNLockoutWindowMin > 0 {
		windowMin = *p.OVPNLockoutWindowMin
	}
	lockMin = DefaultOVPNLockoutMinutes
	if p.OVPNLockoutMinutes != nil && *p.OVPNLockoutMinutes > 0 {
		lockMin = *p.OVPNLockoutMinutes
	}
	return threshold, windowMin, lockMin
}

// FallbackCapable reports whether the inbound can carry fallbacks.
func (in *Inbound) FallbackCapable() bool {
	return (in.Protocol.Type == ProtoVLESS || in.Protocol.Type == ProtoTrojan) &&
		(in.Transport.Type == "" || in.Transport.Type == TransTCP) &&
		(in.Security.Type == SecTLS || in.Security.Type == SecReality)
}

// TransportSpec carries transport-level settings.
type TransportSpec struct {
	Type        Transport `json:"type"`
	Path        string    `json:"path,omitempty"`        // ws / httpupgrade / xhttp
	Host        string    `json:"host,omitempty"`        // ws / httpupgrade / xhttp
	ServiceName string    `json:"serviceName,omitempty"` // grpc
	Mode        string    `json:"mode,omitempty"`        // xhttp: auto / packet-up / stream-up / stream-one
	HeaderType  string    `json:"headerType,omitempty"`  // kcp / tcp header obfuscation
	Seed        string    `json:"seed,omitempty"`        // kcp
	// AcceptProxyProtocol reads the PROXY protocol header sent by a load
	// balancer or relay in front (raw / ws / httpupgrade).
	AcceptProxyProtocol bool `json:"acceptProxyProtocol,omitempty"`
	// TrustedForwardedFor enables sanitized forwarding headers only on a
	// protected loopback listener behind managed Caddy or local cloudflared. Public
	// listeners must use the socket address even if these headers are forged.
	TrustedForwardedFor []string `json:"trustedForwardedFor,omitempty"`
}

// SecuritySpec carries TLS / REALITY settings.
type SecuritySpec struct {
	Type        Security `json:"type"`
	ServerName  string   `json:"serverName,omitempty"`
	ALPN        []string `json:"alpn,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"` // client uTLS fingerprint
	Insecure    bool     `json:"insecure,omitempty"`    // client: skip verify (self-signed)

	CertificateID string `json:"certificateId,omitempty"` // reference into the certificates table
	CertPEM       string `json:"certPem,omitempty"`       // resolved when building a NodeSpec
	KeyPEM        string `json:"keyPem,omitempty"`
	// OpenVPN spec material (design openvpn-module §6): the VPN CA
	// certificate and current CRL, resolved when building a NodeSpec
	// for an openvpn inbound, alongside the server CertPEM/KeyPEM.
	CACertPEM string `json:"caCertPem,omitempty"`
	CRLPEM    string `json:"crlPem,omitempty"`

	RealityDest        string   `json:"realityDest,omitempty"` // host:port of the camouflage site
	RealityServerNames []string `json:"realityServerNames,omitempty"`
	RealityPrivateKey  string   `json:"realityPrivateKey,omitempty"` // encrypted at rest
	RealityPublicKey   string   `json:"realityPublicKey,omitempty"`
	RealityShortIDs    []string `json:"realityShortIds,omitempty"`
	// Optional REALITY server limits (xray): accepted clock skew, the
	// client version range, and rate limits for traffic sent to the target.
	RealityMaxTimeDiff   int            `json:"realityMaxTimeDiff,omitempty"` // ms
	RealityMinClientVer  string         `json:"realityMinClientVer,omitempty"`
	RealityMaxClientVer  string         `json:"realityMaxClientVer,omitempty"`
	RealityLimitUpload   *LimitFallback `json:"realityLimitUpload,omitempty"`
	RealityLimitDownload *LimitFallback `json:"realityLimitDownload,omitempty"`
	RealitySpiderX       string         `json:"realitySpiderX,omitempty"`       // client crawler path
	RealityMldsa65Seed   string         `json:"realityMldsa65Seed,omitempty"`   // ML-DSA-65 signing seed (sealed)
	RealityMldsa65Verify string         `json:"realityMldsa65Verify,omitempty"` // its public key, for clients
	// ECH (Encrypted Client Hello) for TLS security: ECH turns it on;
	// prepareInbound generates the pair under the TLS server name as
	// public name. ECHConfigList is public (clients + DNS record);
	// ECHServerKeys is the private half (sealed at rest).
	ECH           bool   `json:"ech,omitempty"`
	ECHConfigList string `json:"echConfigList,omitempty"`
	ECHServerKeys string `json:"echServerKeys,omitempty"`
}

// LimitFallback rate-limits what REALITY forwards to its target once the
// first AfterBytes bytes have passed.
type LimitFallback struct {
	AfterBytes       int64 `json:"afterBytes,omitempty"`
	BytesPerSec      int64 `json:"bytesPerSec,omitempty"`
	BurstBytesPerSec int64 `json:"burstBytesPerSec,omitempty"`
}

// SniffSpec controls traffic sniffing.
type SniffSpec struct {
	Enabled         bool     `json:"enabled"`
	DestOverride    []string `json:"destOverride,omitempty"`
	RouteOnly       bool     `json:"routeOnly,omitempty"`
	MetadataOnly    bool     `json:"metadataOnly,omitempty"`
	IPsExcluded     []string `json:"ipsExcluded,omitempty"`     // xray: IP / CIDR / geoip:
	DomainsExcluded []string `json:"domainsExcluded,omitempty"` // xray: domain: / geosite:
}

// Inbound is one listener on one node, owned by exactly one core.
type Inbound struct {
	ID                 string             `json:"id"`
	NodeID             string             `json:"nodeId"`
	Tag                string             `json:"tag"`
	Core               CoreType           `json:"core"`
	Listen             string             `json:"listen,omitempty"`
	Port               int                `json:"port"`
	Protocol           ProtocolSpec       `json:"protocol"`
	Transport          TransportSpec      `json:"transport"`
	Security           SecuritySpec       `json:"security"`
	Sniffing           SniffSpec          `json:"sniffing"`
	Extra              json.RawMessage    `json:"extra,omitempty"` // escape hatch: merged verbatim into the native config
	OutboundIPStrategy OutboundIPStrategy `json:"outboundIPStrategy,omitempty"`
	Enabled            bool               `json:"enabled"`
	// MuxGroupID places the inbound behind the node's SNI mux group of
	// that id: the group owns the public port (which equals Port), the
	// spec builder moves the inbound itself to a loopback port.
	MuxGroupID string `json:"muxGroupId,omitempty"`

	// Users is populated only inside a NodeSpec: the users authorised on this
	// inbound at this revision.
	Users []User `json:"users,omitempty"`
}

// Network returns the L4 network(s) the inbound listens on.
func (in *Inbound) Network() string {
	switch in.Protocol.Type {
	case ProtoHysteria2, ProtoTUIC, ProtoIKEv2, ProtoL2TP, ProtoIPSec, ProtoWireGuard:
		return "udp"
	case ProtoOpenVPN:
		if in.Transport.Type == TransTCP {
			return "tcp"
		}
		return "udp"
	case ProtoShadowsocks:
		return "tcp,udp"
	}
	if in.Transport.Type == TransKCP || in.Transport.Type == TransQUIC {
		return "udp"
	}
	return "tcp"
}

// UsesUDP / UsesTCP report which L4 ports the inbound occupies, for conflict checks.
func (in *Inbound) UsesUDP() bool { return strings.Contains(in.Network(), "udp") }
func (in *Inbound) UsesTCP() bool { return strings.Contains(in.Network(), "tcp") }

// Normalize fills implicit defaults so that equivalent inbounds compare equal.
func (in *Inbound) Normalize() {
	if in.Transport.Type == "" {
		in.Transport.Type = TransTCP
	}
	if in.Security.Type == "" {
		in.Security.Type = SecNone
	}
	switch in.Protocol.Type {
	case ProtoHysteria2, ProtoTUIC:
		in.Transport.Type = TransQUIC
		if in.Protocol.Obfs == "" {
			// Servers enable obfs by type; a leftover password would make
			// clients enable it alone.
			in.Protocol.ObfsPassword = ""
		}
		if in.Security.Type == SecNone {
			in.Security.Type = SecTLS
		}
	case ProtoSnell:
		if in.Protocol.SnellVersion == 0 {
			in.Protocol.SnellVersion = 5
		}
	case ProtoAnyTLS, ProtoNaive:
		if in.Security.Type == SecNone {
			in.Security.Type = SecTLS
		}
	}
	if in.Listen == "" {
		in.Listen = "::"
	}
	if in.Protocol.Type != ProtoVLESS || in.Protocol.Flow != "xtls-rprx-vision" ||
		in.Transport.Type != TransTCP || (in.Security.Type != SecTLS && in.Security.Type != SecReality) {
		in.Protocol.VisionUDP443 = false
	}
}

// Validate checks structural consistency that does not depend on a core.
func (in *Inbound) Validate() error {
	if !in.OutboundIPStrategy.IsAuto() && len(in.Extra) > 0 {
		var extra map[string]any
		if err := json.Unmarshal(in.Extra, &extra); err != nil {
			return err
		}
		for _, key := range []string{"tag", "detour"} {
			if _, ok := extra[key]; ok {
				return fmt.Errorf("outbound IP strategy cannot override inbound %s", key)
			}
		}
	}
	if err := in.OutboundIPStrategy.Validate(); err != nil {
		return err
	}
	if in.Tag == "" {
		return fmt.Errorf("tag is required")
	}
	if in.Port <= 0 || in.Port > 65535 {
		return fmt.Errorf("port %d out of range", in.Port)
	}
	if !slices.Contains(knownProtocols, in.Protocol.Type) {
		return fmt.Errorf("unknown protocol %q", in.Protocol.Type)
	}
	if in.Security.Type == SecReality {
		if in.Security.RealityDest == "" || len(in.Security.RealityServerNames) == 0 {
			return fmt.Errorf("reality requires dest and serverNames")
		}
	}
	if in.Protocol.Type == ProtoShadowsocks && in.Protocol.Method == "" {
		return fmt.Errorf("shadowsocks requires method")
	}
	if in.Protocol.Type == ProtoSnell {
		if err := in.ValidateSnell(); err != nil {
			return err
		}
	}
	if in.Protocol.Type == ProtoOpenVPN {
		for name, v := range map[string]*int{
			"ovpnLockoutThreshold": in.Protocol.OVPNLockoutThreshold,
			"ovpnLockoutWindowMin": in.Protocol.OVPNLockoutWindowMin,
			"ovpnLockoutMinutes":   in.Protocol.OVPNLockoutMinutes,
		} {
			if v != nil && *v < 0 {
				return fmt.Errorf("%s must not be negative", name)
			}
		}
		if err := ValidateOVPNServerDirectives(in.Protocol.OVPNServerDirectives); err != nil {
			return err
		}
		if err := ValidateOVPNClientDirectives(in.Protocol.OVPNClientExtra); err != nil {
			return err
		}
		switch in.Protocol.OVPNInterClient {
		case "", OVPNInterOff, OVPNInterGroup, OVPNInterAll:
		default:
			return fmt.Errorf("openvpn inter-client grade %q is not one of off/group/all", in.Protocol.OVPNInterClient)
		}
		for _, r := range in.Protocol.OVPNGroupRules {
			if r.From == "" || r.To == "" {
				return fmt.Errorf("openvpn group rule needs both from and to groups")
			}
			if r.From == r.To {
				return fmt.Errorf("openvpn group rule %q -> %q is intra-group; intra-group traffic follows the inter-client grade, not a rule", r.From, r.To)
			}
		}
		if in.Protocol.OVPNDMZUser != "" && !in.Protocol.OVPNStaticIP {
			return fmt.Errorf("openvpn DMZ host requires static IP allocation (ovpnStaticIp) so the DMZ client owns a pinned tunnel address")
		}
		if err := in.Protocol.ValidateOVPNKnobs(); err != nil {
			return err
		}
	}
	if in.Protocol.Type == ProtoWireGuard {
		// The mesh is IPv4-only in its first version (design §1):
		// the pool must be a valid IPv4 CIDR, and the server
		// keypair must be present (the panel generates it at
		// creation; an inbound without it can never serve).
		if in.Protocol.VPNPoolV4 == "" {
			return fmt.Errorf("wireguard inbound requires an IPv4 pool (vpnPoolV4)")
		}
		if _, ipnet, err := net.ParseCIDR(in.Protocol.VPNPoolV4); err != nil || ipnet.IP.To4() == nil {
			return fmt.Errorf("wireguard pool %q is not a valid IPv4 CIDR", in.Protocol.VPNPoolV4)
		}
		if in.Protocol.WGServerPublicKey == "" || in.Protocol.WGServerPrivateKey == "" {
			return fmt.Errorf("wireguard inbound is missing its server keypair")
		}
		if mtu := in.Protocol.WGMTU; mtu != 0 && (mtu < 576 || mtu > 9000) {
			return fmt.Errorf("wireguard MTU %d out of range (576-9000)", mtu)
		}
		for _, r := range in.Protocol.WGRoutes {
			if _, ipnet, err := net.ParseCIDR(r); err != nil || ipnet.IP.To4() == nil {
				return fmt.Errorf("wireguard pushed route %q is not a valid IPv4 CIDR", r)
			}
		}
		if err := in.Protocol.WGGroupRules.Validate(); err != nil {
			return err
		}
	}
	if len(in.Extra) > 0 && !json.Valid(in.Extra) {
		return fmt.Errorf("extra is not valid JSON")
	}
	return nil
}

// CDNCapable reports whether clients may reach this inbound through a CDN.
func (in *Inbound) CDNCapable() bool {
	if in.Security.Type == SecReality {
		return false
	}
	switch in.Transport.Type {
	case TransWS, TransHTTPUpgrade, TransGRPC, TransXHTTP:
		return true
	}
	return false
}
