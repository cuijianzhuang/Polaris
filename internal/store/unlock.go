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
	// ConsumerOf is the backend node id steering this node ("" = not a
	// consumer).
	ConsumerOf string `gorm:"size:64;index"`
	UpdatedAt  time.Time
}
