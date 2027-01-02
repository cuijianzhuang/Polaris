package store

import (
	"encoding/json"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Outbound is a node egress (persisted model.Outbound).
type Outbound struct {
	ID               string             `gorm:"primaryKey;size:32" json:"id"`
	NodeID           string             `gorm:"size:32;index;uniqueIndex:idx_out_node_tag" json:"nodeId"`
	Tag              string             `gorm:"size:64;uniqueIndex:idx_out_node_tag" json:"tag"`
	Type             model.OutboundType `gorm:"size:16" json:"type"`
	Settings         json.RawMessage    `gorm:"type:text;serializer:rawjson" json:"settings,omitempty"`
	SourceNodeID     string             `gorm:"size:32;index" json:"sourceNodeId,omitempty"`
	NodeRefInboundID string             `gorm:"size:32;index" json:"nodeRefInboundId"`
	Detour           string             `gorm:"size:64" json:"detour"`
	ChainID          string             `gorm:"size:32;index" json:"chainId"` // managed by a chain
	ServiceUserID    string             `gorm:"size:32" json:"serviceUserId"` // node_ref credentials
	Remark           string             `gorm:"size:255" json:"remark"`
	CreatedAt        time.Time          `json:"createdAt"`
	UpdatedAt        time.Time          `json:"updatedAt"`
}

// ChainHop is one node in a relay chain. The last hop is the landing inbound.
type ChainHop struct {
	NodeID     string `json:"nodeId"`
	InboundID  string `json:"inboundId,omitempty"`  // proxy mode: relay inbound; last hop: landing inbound
	Port       int    `json:"port,omitempty"`       // l4 mode: listen port on the relay
	TunnelPort int    `json:"tunnelPort,omitempty"` // managed tunnel receiver on this hop
}

// ForwardRemote is one target of a standalone forward rule.
type ForwardRemote struct {
	Addr    string `json:"addr"` // host:port
	Weight  int    `json:"weight,omitempty"`
	Enabled bool   `json:"enabled"`
}

// ForwardEntitlement is what a plan grants for self-service forwarding;
// FwdMax 0 = none. Users hold a copy, applied with the plan.
type ForwardEntitlement struct {
	FwdMax       int     `json:"fwdMax"`    // rules
	FwdPortLo    int     `json:"fwdPortLo"` // listen port range (0 = 10000–60000)
	FwdPortHi    int     `json:"fwdPortHi"`
	FwdTraffic   int64   `json:"fwdTraffic"`   // bytes per period, 0 = unlimited
	FwdRate      float64 `json:"fwdRate"`      // multiplier on top of the node's (0 = 1)
	FwdSpeedMbps int     `json:"fwdSpeedMbps"` // per rule, each direction; 0 = unlimited
}

// ForwardRule is a standalone L4 port forward on a node (realm).
type ForwardRule struct {
	ID         string                `gorm:"primaryKey;size:32" json:"id"`
	NodeID     string                `gorm:"size:32;index" json:"nodeId"`
	UserID     string                `gorm:"size:32;index" json:"userId,omitempty"` // owner of a self-service rule ("" = admin's)
	Engine     string                `gorm:"size:8" json:"engine"`                  // "" realm / gost
	Name       string                `gorm:"size:64" json:"name"`
	ListenIP   string                `gorm:"size:64" json:"listenIp"`
	ListenPort int                   `json:"listenPort"`
	Network    string                `gorm:"size:16" json:"network"` // tcp / udp / tcp,udp
	Remotes    JSON[[]ForwardRemote] `json:"remotes"`
	Balance    string                `gorm:"size:16" json:"balance"` // "" (first only, extras as fallback list) / roundrobin / iphash
	Failover   bool                  `json:"failover"`               // drop unreachable remotes (probed from the node)
	Through    string                `gorm:"size:64" json:"through"`
	// Tunnel between a relay realm (role client) and a landing realm (role
	// server): ws / tls / wss with Host / Path / SNI.
	TunnelRole  string                `gorm:"size:8" json:"tunnelRole"` // "" / client / server
	TunnelType  string                `gorm:"size:8" json:"tunnelType"` // ws / tls / wss
	TunnelHost  string                `gorm:"size:255" json:"tunnelHost"`
	TunnelPath  string                `gorm:"size:255" json:"tunnelPath"`
	TunnelSNI   string                `gorm:"size:255" json:"tunnelSni"`
	TunnelAuth  string                `gorm:"size:128" json:"tunnelAuth"` // gost relay password
	RateIn      int                   `json:"rateIn"`                     // gost: KB/s, 0 = unlimited
	RateOut     int                   `json:"rateOut"`
	MaxConns    int                   `json:"maxConns"` // gost: concurrent connections
	SendProxy   int                   `json:"sendProxy"`
	AcceptProxy bool                  `json:"acceptProxy"`
	Enabled     bool                  `json:"enabled"`
	Health      JSON[map[string]bool] `json:"health"` // remote -> down (failover)
	Remark      string                `gorm:"size:255" json:"remark"`
	CreatedAt   time.Time             `json:"createdAt"`
	UpdatedAt   time.Time             `json:"updatedAt"`
}

// HopProbe is the latest latency measurement of one hop.
type HopProbe struct {
	NodeID    string `json:"nodeId"`
	LatencyMs int    `json:"latencyMs"`
	OK        bool   `json:"ok"`
	Skipped   bool   `json:"skipped,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Chain is an ingress relay path to a landing inbound.
type Chain struct {
	BatchID       string                 `gorm:"size:32;index" json:"batchId,omitempty"` // multi-entry creation group
	Managed       bool                   `gorm:"default:false" json:"managed"`
	Disabled      bool                   `gorm:"default:false" json:"disabled"`
	TunnelType    string                 `gorm:"size:16" json:"tunnelType,omitempty"`
	TunnelAuth    string                 `gorm:"type:text" json:"-"` // sealed, managed tunnel only
	TargetRevs    JSON[map[string]int64] `json:"targetRevs,omitempty"`
	ID            string                 `gorm:"primaryKey;size:32" json:"id"`
	Name          string                 `gorm:"size:64;uniqueIndex" json:"name"`
	Mode          string                 `gorm:"size:8" json:"mode"` // l4 / proxy
	Hops          JSON[[]ChainHop]       `json:"hops"`
	ServiceUserID string                 `gorm:"size:32" json:"serviceUserId"`
	Probe         JSON[[]HopProbe]       `json:"probe"`
	ProbedAt      *time.Time             `json:"probedAt"`
	Remark        string                 `gorm:"size:255" json:"remark"`
	CreatedAt     time.Time              `json:"createdAt"`
	UpdatedAt     time.Time              `json:"updatedAt"`
}

// RoutingRule is a persisted model.RouteRule.
type RoutingRule struct {
	ID          string                 `gorm:"primaryKey;size:32" json:"id"`
	NodeID      string                 `gorm:"size:32;index" json:"nodeId"`
	Match       JSON[model.RouteMatch] `json:"match"`
	OutboundTag string                 `gorm:"size:64" json:"outboundTag"`
	Priority    int                    `json:"priority"`
	ChainID     string                 `gorm:"size:32;index" json:"chainId"` // managed by a chain
	Remark      string                 `gorm:"size:255" json:"remark"`
	CreatedAt   time.Time              `json:"createdAt"`
}

// InboundTemplate generates inbounds on many nodes.
type InboundTemplate struct {
	ID          string               `gorm:"primaryKey;size:32" json:"id"`
	Name        string               `gorm:"size:64;uniqueIndex" json:"name"`
	Builtin     bool                 `json:"builtin"`
	Description string               `gorm:"size:255" json:"description"`
	Items       JSON[[]TemplateItem] `json:"items"`
	Groups      JSON[[]string]       `json:"groups"`
	BoundLabels JSON[[]string]       `json:"boundLabels"`
	CreatedAt   time.Time            `json:"createdAt"`
	UpdatedAt   time.Time            `json:"updatedAt"`
}

// TemplateRun holds an immutable preview and its per-node application result.
// Snapshot contains generated credentials and is encrypted by the panel.
type TemplateRun struct {
	ID         string          `gorm:"primaryKey;size:32" json:"id"`
	TemplateID string          `gorm:"size:32;index" json:"templateId"`
	State      string          `gorm:"size:16;index" json:"state"`
	Snapshot   string          `json:"-"`
	Results    json.RawMessage `gorm:"type:text;serializer:rawjson" json:"-"`
	ExpiresAt  time.Time       `gorm:"index" json:"expiresAt"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

// TemplateItem describes one inbound a template generates.
type TemplateItem struct {
	OutboundIPStrategy model.OutboundIPStrategy `json:"outboundIPStrategy,omitempty"`
	Key                string                   `json:"key"` // stable id within the template
	Name               string                   `json:"name,omitempty"`
	Core               model.CoreType           `json:"core"` // concrete core or auto
	Protocol           model.ProtocolSpec       `json:"protocol"`
	Transport          model.TransportSpec      `json:"transport"`
	Security           model.SecuritySpec       `json:"security"`
	Sniffing           model.SniffSpec          `json:"sniffing"`
	Port               PortPolicy               `json:"port"`
	TagPattern         string                   `json:"tagPattern"` // e.g. "{node.name}-{protocol}"
	Cert               string                   `json:"cert"`       // acme / wildcard:<certId> / selfsigned / none
	Endpoints          []EndpointTemplate       `json:"endpoints"`
}

// PortPolicy picks ports per node.
type PortPolicy struct {
	Mode  string `json:"mode"` // fixed / range
	Fixed int    `json:"fixed,omitempty"`
	Min   int    `json:"min,omitempty"`
	Max   int    `json:"max,omitempty"`
}

// EndpointTemplate generates endpoints for each generated inbound.
type EndpointTemplate struct {
	Kind         string `json:"kind"` // direct / cdn / relay
	CDNProfileID string `json:"cdnProfileId,omitempty"`
	RelayChainID string `json:"relayChainId,omitempty"`
	Address      string `json:"address,omitempty"` // may use variables
	Port         int    `json:"port,omitempty"`
}
