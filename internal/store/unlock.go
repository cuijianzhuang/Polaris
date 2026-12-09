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
	// ConsumerOf is the legacy single-backend steering target (""
	// = not a consumer). ConsumerRoutes refines it per service.
	ConsumerOf string `gorm:"size:64;index"`
	// ConsumerRoutes maps unlock service key -> backend node id (""
	// clears that service). It overlays ConsumerOf, which supplies the
	// target for every service not listed here.
	ConsumerRoutes JSON[map[string]string] `json:"consumerRoutes"`
	UpdatedAt  time.Time
}
