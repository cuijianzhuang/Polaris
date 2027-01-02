package store

import (
	"encoding/json"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Node is one managed server running an agent.
type Node struct {
	ID            string         `gorm:"primaryKey;size:32" json:"id"`
	Name          string         `gorm:"size:64;uniqueIndex" json:"name"`
	Address       string         `gorm:"size:255" json:"address"` // public host/IP used in subscriptions
	Domain        string         `gorm:"size:255" json:"domain"`  // optional, for ACME and {node.domain}
	Region        string         `gorm:"size:64" json:"region"`
	Flag          string         `gorm:"size:8" json:"flag"` // ISO country code for emoji flags
	Lat           *float64       `json:"lat"`                // optional map position, degrees; both or neither
	Lng           *float64       `json:"lng"`
	Labels        JSON[[]string] `json:"labels"`
	AgentVersion  string         `gorm:"size:32" json:"agentVersion"`
	AgentFeatures JSON[[]string] `json:"agentFeatures"`
	Arch          string         `gorm:"size:16" json:"arch"`               // agent GOARCH, "" until a new agent reports it
	Status        string         `gorm:"size:16;index" json:"status"`       // pending / online / offline / syncing / error
	StatusHidden  bool           `gorm:"default:false" json:"statusHidden"` // left off the public status page
	// OwnerID is the portal user who brought this node ("" = the admin's
	// own node). User-owned nodes serve only their owner's accounts.
	OwnerID string `gorm:"size:32;index" json:"ownerId"`
	// ReviewState gates user-owned nodes: pending / approved / rejected.
	// "" = not applicable (admin nodes and pre-existing rows count as
	// approved). Unapproved user nodes receive no configuration.
	ReviewState string `gorm:"size:16" json:"reviewState"`
	// DisplayName is the owner-chosen name of a user-owned node. Their
	// internal Name is generated ("un-<id>") because Name is globally
	// unique and two users may well pick the same display name.
	DisplayName string `gorm:"size:64" json:"displayName"`
	// PublicName is the name the public service status page shows for an
	// admin node; "" falls back to Name there. The snapshot never carries
	// the internal Name alongside it.
	PublicName   string              `gorm:"size:64" json:"publicName"`
	ProbeMode    string              `gorm:"size:16" json:"probeMode"` // empty/inherit, custom, off
	ProbeTargets JSON[[]ProbeTarget] `json:"-"`                        // independent targets; never expose addresses in node/public views
	LastSeen     *time.Time          `json:"lastSeen"`
	DesiredRev   int64               `json:"desiredRev"`
	AppliedRev   int64               `json:"appliedRev"`
	LastError    string              `gorm:"size:2000" json:"lastError"`
	DefaultCore  model.CoreType      `gorm:"size:16" json:"defaultCore"`
	TrafficRate  float64             `gorm:"default:1" json:"trafficRate"` // billing multiplier
	System       JSON[SystemInfo]    `json:"system"`
	TokenHash    string              `gorm:"size:64;index" json:"-"`
	TokenExpires *time.Time          `json:"-"`
	CertSerial   string              `gorm:"size:64" json:"-"`
	Revoked      bool                `json:"revoked"`
	SortOrder    int                 `json:"sortOrder"`
	DDNS         bool                `json:"ddns"`       // follow the agent-detected public IP
	NoFirewall   bool                `json:"noFirewall"` // don't let the agent manage host firewall ports
	// XrayAccessLog opts this node into destination-shape collection via
	// the xray access log (design §4.2/D4): off by default because the
	// log is bulky on busy nodes and holds every user's destinations on
	// local disk. Only meaningful on nodes running an xray core.
	XrayAccessLog bool       `json:"xrayAccessLog"`
	PublicIPv4    string     `gorm:"size:64" json:"publicIpv4"`
	PublicIPv6    string     `gorm:"size:64" json:"publicIpv6"`
	IPChangedAt   *time.Time `json:"ipChangedAt"`
	// Level is the tier a group needs to reach this node (0 = not tiered:
	// only explicit grants apply).
	Level int `json:"level"`
	// Line is the node's line label (普通 / BGP / CN2 GIA / IEPL / IPLC /
	// ...), shown next to the node name in the panel and appended to
	// subscription node names (or placed via the {line} template var).
	Line string `gorm:"size:32" json:"line"`
	// Server traffic: what the host's NICs moved this billing cycle, against
	// the provider's monthly allowance. NetMode decides what counts: "sum"
	// (up + down, default), "up", "down" or "max".
	NetLimit          int64      `json:"netLimit"` // bytes per cycle, 0 = unlimited
	NetMode           string     `gorm:"size:8" json:"netMode"`
	NetResetDay       int        `json:"netResetDay"` // day of month the cycle restarts, 0 = never
	NetWarnPct        int        `json:"netWarnPct"`  // alert at this share of the limit, 0 = 80
	NetOffset         int64      `json:"netOffset"`   // added to the counted total (calibration)
	NetRx             int64      `json:"netRx"`       // received this cycle
	NetTx             int64      `json:"netTx"`       // sent this cycle
	NetCycleStart     *time.Time `json:"netCycleStart"`
	NetWarned         int        `json:"netWarned"` // 1 = threshold alert sent, 2 = over-limit alert sent
	NetLastRx         uint64     `json:"-"`         // last reported NIC counters
	NetLastTx         uint64     `json:"-"`
	NetBaseline       bool       `json:"-"`
	NetEpoch          string     `gorm:"size:64" json:"-"`
	NetBootID         string     `gorm:"size:64" json:"-"`
	NetSampleUptime   uint64     `json:"-"`
	NetObservedAt     *time.Time `json:"-"`
	NetBaselineAt     *time.Time `json:"-"`
	NetBaselineReason string     `gorm:"size:32" json:"-"`
	NetLastGapAt      *time.Time `json:"-"` // receipt of the first accepted sample after a long gap
	NetLastGapSeconds int64      `json:"-"`
	// RelayFor declares externally configured relay targets for diagnostics.
	// Managed chains are derived separately; this never configures forwarding
	// or turns this node's observed client addresses into relay addresses.
	RelayFor  JSON[[]string] `json:"relayFor,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
}

// SystemInfo is the latest heartbeat snapshot of a node.
type SystemInfo struct {
	CPU      float64 `json:"cpu"`
	Mem      float64 `json:"mem"`
	RxBps    uint64  `json:"rxBps"`
	TxBps    uint64  `json:"txBps"`
	Uptime   uint64  `json:"uptime"`
	Load1    float64 `json:"load1"`
	Hostname string  `json:"hostname"`
	// Reported by agents from this release on; zero before.
	Disk      float64 `json:"disk,omitempty"`
	MemTotal  uint64  `json:"memTotal,omitempty"`
	DiskTotal uint64  `json:"diskTotal,omitempty"`
	Cores     uint32  `json:"cores,omitempty"`
	OS        string  `json:"os,omitempty"`
	// Probe metrics added later still; zero from older agents.
	Load5     float64 `json:"load5,omitempty"`
	Load15    float64 `json:"load15,omitempty"`
	Swap      float64 `json:"swap,omitempty"`
	SwapTotal uint64  `json:"swapTotal,omitempty"`
	Processes uint32  `json:"processes,omitempty"`
	TCPConns  uint32  `json:"tcpConns,omitempty"`
	UDPConns  uint32  `json:"udpConns,omitempty"`
}

// Core is a core instance installed (or desired) on a node.
type Core struct {
	ID                string                   `gorm:"primaryKey;size:32" json:"id"`
	NodeID            string                   `gorm:"size:32;uniqueIndex:idx_core_node_type" json:"nodeId"`
	Type              model.CoreType           `gorm:"size:16;uniqueIndex:idx_core_node_type" json:"type"`
	Version           string                   `gorm:"size:32" json:"version"`
	Status            string                   `gorm:"size:16" json:"status"` // running / stopped / installing / error
	PID               int                      `gorm:"column:pid" json:"pid"`
	IsDefault         bool                     `json:"isDefault"`
	StartedAt         *time.Time               `json:"startedAt"`
	Error             string                   `gorm:"size:2000" json:"error"`
	InstalledVersions JSON[[]string]           `json:"installedVersions"`
	RunningVersion    string                   `gorm:"size:32" json:"runningVersion"` // version the agent reports running
	PrevVersion       string                   `gorm:"size:32" json:"prevVersion"`    // version before the last switch (rollback target)
	NoUserTraffic     bool                     `json:"noUserTraffic"`                 // core reports no per-user traffic (official sing-box)
	DestStats         bool                     `json:"destStats"`                     // core on this node produces destination-shape aggregates (design §5.2)
	TrafficMeter      JSON[model.TrafficMeter] `json:"trafficMeter"`
	Inbounds          int                      `gorm:"-" json:"inbounds"`
	CreatedAt         time.Time                `json:"createdAt"`
	UpdatedAt         time.Time                `json:"updatedAt"`
}

// Inbound is the persisted form of model.Inbound.
type Inbound struct {
	ID        string                    `gorm:"primaryKey;size:32" json:"id"`
	NodeID    string                    `gorm:"size:32;index;uniqueIndex:idx_inbound_node_tag" json:"nodeId"`
	Core      model.CoreType            `gorm:"size:16" json:"core"`
	Tag       string                    `gorm:"size:64;uniqueIndex:idx_inbound_node_tag" json:"tag"`
	Listen    string                    `gorm:"size:64" json:"listen"`
	Port      int                       `json:"port"`
	Protocol  JSON[model.ProtocolSpec]  `json:"protocol"`
	Transport JSON[model.TransportSpec] `json:"transport"`
	Security  JSON[model.SecuritySpec]  `json:"security"`
	Sniffing  JSON[model.SniffSpec]     `json:"sniffing"`
	Extra     json.RawMessage           `gorm:"type:text;serializer:rawjson" json:"extra,omitempty"`
	Enabled   bool                      `json:"enabled"`
	// DispatchBlock is the spec builder's latest verdict on why this
	// inbound is NOT being dispatched to its node ("" = dispatched, or
	// never evaluated). It holds a machine-readable code the UI turns
	// into a localised reason: "feature:<agent-feature>" when the node
	// does not advertise a required capability, or a material code
	// ("cert" / "psk" / "tlskey" / "protocol") for a VPN inbound whose
	// key material is missing (see panel.vpnDispatchBlock). Only VPN
	// core inbounds are ever blocked today.
	DispatchBlock      string                   `gorm:"size:80" json:"dispatchBlock,omitempty"`
	TemplateID         string                   `gorm:"size:32;index" json:"templateId,omitempty"`
	TemplateItemKey    string                   `gorm:"size:64" json:"templateItemKey,omitempty"` // which template item generated it
	OverriddenFields   JSON[[]string]           `json:"overriddenFields"`
	ServiceOnly        bool                     `json:"serviceOnly"`                    // internal service inbound, hidden from subscriptions
	RelayOnly          bool                     `gorm:"default:false" json:"relayOnly"` // publication policy; keep only relay endpoints
	OutboundIPStrategy model.OutboundIPStrategy `gorm:"size:24" json:"outboundIPStrategy"`
	RelayAccess        JSON[RelayAccessPolicy]  `json:"relayAccess"`
	OutboundTag        string                   `gorm:"size:64" json:"outboundTag"` // route all traffic of this inbound to an outbound
	SpeedLimitMbps     int                      `json:"speedLimitMbps"`             // port bandwidth cap on the node (tc), 0 = none
	Remark             string                   `gorm:"size:255" json:"remark"`
	// MuxGroupID: the SNI mux group this inbound belongs to ("" = it owns
	// its port itself). Members share the group's public port.
	MuxGroupID string    `gorm:"size:32;index" json:"muxGroupId,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// MuxGroup is one SNI mux group on a node: the agent listens on Port and
// passes TLS connections through to member inbounds (Inbound.MuxGroupID)
// by ClientHello SNI. Unmatched traffic follows the fallback: a member
// inbound (FallbackKind "member", FallbackInboundID) or an external
// host:port (FallbackKind "external", FallbackTarget).
type MuxGroup struct {
	ID     string `gorm:"primaryKey;size:32" json:"id"`
	NodeID string `gorm:"size:32;index;uniqueIndex:idx_muxgroup_node_port" json:"nodeId"`
	Name   string `gorm:"size:64" json:"name"`
	Listen string `gorm:"size:64" json:"listen"` // "" = all interfaces
	Port   int    `gorm:"uniqueIndex:idx_muxgroup_node_port" json:"port"`
	// FallbackKind: "" (drop) / "member" / "external".
	FallbackKind      string    `gorm:"size:16" json:"fallbackKind"`
	FallbackInboundID string    `gorm:"size:32" json:"fallbackInboundId,omitempty"`
	FallbackTarget    string    `gorm:"size:255" json:"fallbackTarget,omitempty"` // host:port
	Enabled           bool      `json:"enabled"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type RelayAccessPolicy struct {
	Enabled         bool                `json:"enabled"`
	ProxyProtocol   int                 `json:"proxyProtocol"`
	SourceOverrides map[string][]string `json:"sourceOverrides,omitempty"`
}

// NodeNetBoot remembers accepted host boots even after the node moves to a
// new source. Retired boot IDs cannot be reused by a delayed heartbeat.
type NodeNetBoot struct {
	NodeID     string `gorm:"primaryKey;size:32"`
	BootID     string `gorm:"primaryKey;size:64"`
	LastUptime uint64
	Retired    bool
	UpdatedAt  time.Time
}

// NodeCost is what a node's server costs and when it renews. Cycle: month,
// quarter, halfyear, year or once.
type NodeCost struct {
	NodeID     string     `gorm:"primaryKey;size:32" json:"nodeId"`
	Provider   string     `gorm:"size:64" json:"provider"`
	Amount     float64    `json:"amount"`
	Currency   string     `gorm:"size:8" json:"currency"`
	Cycle      string     `gorm:"size:16" json:"cycle"`
	ExpireAt   *time.Time `json:"expireAt"`
	RenewalDay int        `json:"-"` // retain the billing day through shorter months
	Revision   uint64     `json:"revision"`
	AutoRenew  bool       `json:"autoRenew"`
	Note       string     `gorm:"size:255" json:"note"`
	WarnedFor  string     `gorm:"size:10" json:"-"` // expiry date the reminder was sent for
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// NodeProvider links a node to its hosting provider's API (BandwagonHost
// KiwiVM): the panel reads the plan and traffic, and with Sync calibrates
// the node's traffic cycle to the provider's figures.
type NodeProvider struct {
	NodeID    string     `gorm:"primaryKey;size:32" json:"nodeId"`
	Kind      string     `gorm:"size:16" json:"kind"` // bandwagon
	VEID      string     `gorm:"size:32" json:"veid"`
	APIKey    string     `gorm:"type:text" json:"-"` // sealed
	Sync      bool       `json:"sync"`
	Info      string     `gorm:"type:text" json:"-"` // last provider.Info (JSON)
	LastSync  *time.Time `json:"lastSync"`
	LastError string     `gorm:"size:255" json:"lastError"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// ProbeTarget is an address every node measures its latency to (TCP
// connect time), e.g. one China Telecom / Unicom / Mobile endpoint each.
type ProbeTarget struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	Name      string    `gorm:"size:64" json:"name"`
	Carrier   string    `gorm:"size:8" json:"carrier"` // ct / cu / cm / "" (other): the colour in charts
	Addr      string    `gorm:"size:255" json:"addr"`  // host:port
	SortOrder int       `json:"sortOrder"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"createdAt"`
}

// NodeLatency folds one node's probes of a target into a 5-minute slot.
type NodeLatency struct {
	NodeID   string    `gorm:"primaryKey;size:32" json:"-"`
	TargetID string    `gorm:"primaryKey;size:32" json:"target"`
	At       time.Time `gorm:"primaryKey;index" json:"t"`
	Sent     int       `json:"sent"`
	Lost     int       `json:"lost"`
	SumMs    float64   `json:"-"`
	MinMs    float64   `json:"min"`
	MaxMs    float64   `json:"max"`
	LastMs   float64   `json:"last"` // 0 when the last probe failed
	LastAt   time.Time `json:"lastAt"`
}

// Certificate is a TLS certificate distributed to nodes.
type Certificate struct {
	ID        string     `gorm:"primaryKey;size:32" json:"id"`
	Domain    string     `gorm:"size:255;index" json:"domain"`
	Provider  string     `gorm:"size:32" json:"provider"` // acme / selfsigned / manual / cf-origin
	Challenge string     `gorm:"size:8" json:"challenge"` // acme: dns (Cloudflare) / http (node port 80)
	NodeID    string     `gorm:"size:32" json:"nodeId"`   // acme http: node that answers the challenge
	Cert      string     `gorm:"type:text" json:"cert"`
	Key       string     `gorm:"type:text" json:"-"` // sealed
	ExpireAt  *time.Time `json:"expireAt"`
	AutoRenew bool       `json:"autoRenew"`
	LastError string     `gorm:"size:2000" json:"lastError"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// ConfigRevision is one rendered NodeSpec; any revision can be rolled back to.
type ConfigRevision struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	NodeID    string    `gorm:"size:32;uniqueIndex:idx_rev_node" json:"nodeId"`
	Rev       int64     `gorm:"uniqueIndex:idx_rev_node" json:"rev"`
	Spec      string    `gorm:"type:text" json:"-"` // sealed JSON
	Reason    string    `gorm:"size:255" json:"reason"`
	Status    string    `gorm:"size:16" json:"status"` // pending / applied / failed
	Method    string    `gorm:"size:8" json:"method"`  // hot / reload
	Error     string    `gorm:"size:2000" json:"error"`
	CreatedAt time.Time `json:"createdAt"`
}

// InboundHealth is the latest reachability probe of an inbound from the
// panel (TCP connect, plus a TLS handshake for TLS / REALITY).
type InboundHealth struct {
	InboundID string    `gorm:"primaryKey;size:32" json:"-"`
	OK        bool      `json:"ok"`
	LatencyMs int       `json:"latencyMs"`
	Error     string    `gorm:"size:255" json:"error"`
	Fails     int       `json:"fails"` // consecutive failures
	Alerted   bool      `json:"-"`
	Since     time.Time `json:"since"` // when the current state began
	CheckedAt time.Time `json:"checkedAt"`
}

// Endpoint is one way for clients to reach an inbound (direct / cdn / relay).
type Endpoint struct {
	ID           string    `gorm:"primaryKey;size:32" json:"id"`
	ShareName    string    `gorm:"size:64" json:"shareName,omitempty"` // explicit managed-relay subscription name
	InboundID    string    `gorm:"size:32;index" json:"inboundId"`
	Kind         string    `gorm:"size:16;index:idx_endpoints_cdn_profile_kind,priority:2" json:"kind"` // direct / cdn / relay
	Address      string    `gorm:"size:255" json:"address"`
	Port         int       `json:"port"`
	SNI          string    `gorm:"size:255" json:"sni"`
	Host         string    `gorm:"size:255" json:"host"`
	Path         string    `gorm:"size:255" json:"path"`
	CDNProfileID string    `gorm:"size:32;index:idx_endpoints_cdn_profile_kind,priority:1" json:"cdnProfileId"`
	RelayChainID string    `gorm:"size:32;index" json:"relayChainId"`
	Remark       string    `gorm:"size:255" json:"remark"`
	SortOrder    int       `json:"sortOrder"`
	CreatedAt    time.Time `json:"createdAt"`
}
