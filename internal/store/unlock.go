package store

import "time"

// NodeUnlock is a node's DNS-unlock role (design
// docs/design/dns-unlock.md): whether it serves as an unlock backend
// (SNI egress + steering resolver) and, as a consumer, which backend
// steers its streaming domains. One row per node; absence means the
// node takes no part. This is configuration, not runtime state.
type NodeUnlock struct {
	NodeID         string `gorm:"primaryKey;size:64"`
	BackendEnabled bool
	// DNSPort is the backend resolver's port (default 53).
	DNSPort int
	// Disabled is the per-node master switch for the unlock service
	// (node settings). Zero value keeps existing rows serving; when
	// true the node neither serves as a backend nor consumes, and its
	// routes fail over / fall back like an offline backend's.
	Disabled bool
	// Health is the backend's last agent-reported listener status
	// (model.UnlockHealth JSON) with its poll time; empty until the
	// first unlock-status-v1 poll lands.
	Health   string
	HealthAt time.Time
	// PublicService offers this backend as an external unlock service:
	// portal users may authorize their own IP and use the resolver /
	// egress directly (requires the global unlock_public_enabled).
	PublicService bool
	// ConsumerOf is the legacy single-backend steering target (""
	// = not a consumer). ConsumerRoutes refines it per service.
	ConsumerOf string `gorm:"size:64;index"`
	// ConsumerRoutes maps unlock service key -> backend node id (""
	// clears that service). It overlays ConsumerOf, which supplies the
	// target for every service not listed here.
	ConsumerRoutes JSON[map[string]string] `json:"consumerRoutes"`
	UpdatedAt      time.Time
}

// UnlockClient authorizes one portal user's source IP on one public
// unlock backend (the classic DNS-unlock IP-allowlist model). The IP
// is the address the user authorized from; it joins the backend's
// allow-list alongside consumer node IPs.
type UnlockClient struct {
	UserID        string `gorm:"primaryKey;size:64"`
	BackendNodeID string `gorm:"primaryKey;size:64;index"`
	IP            string `gorm:"size:64"`
	UpdatedAt     time.Time
}
