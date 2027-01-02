package store

import "time"

// ClusterMember is one running panel instance, refreshed every few seconds;
// the admin UI lists them when several instances share a database.
type ClusterMember struct {
	MemberID   string    `gorm:"size:32;index"`
	InstanceID string    `gorm:"primaryKey;size:64"`
	Host       string    `gorm:"size:255"`
	Version    string    `gorm:"size:64"`
	Edition    string    `gorm:"size:32"`
	StartedAt  time.Time `gorm:"not null"`
	SeenAt     time.Time `gorm:"not null;index"`
}

// ClusterLease is a lease held by one panel instance (the leader runs the
// scheduled jobs when several instances share a database).
type ClusterLease struct {
	Name      string    `gorm:"primaryKey;size:32"`
	Holder    string    `gorm:"size:64"`
	ExpiresAt time.Time `gorm:"not null"`
}

// AgentPresence records which panel instance holds a node's agent stream,
// so every instance knows the node is online and where to send commands.
type AgentPresence struct {
	NodeID     string    `gorm:"primaryKey;size:32"`
	InstanceID string    `gorm:"size:32"`
	SeenAt     time.Time `gorm:"index"`
}

// EphemeralKV holds short-lived sealed values (sign-in codes, OAuth states)
// shared by every panel instance on the database.
type EphemeralKV struct {
	Name      string    `gorm:"primaryKey;size:160"`
	Value     string    `gorm:"type:text"`
	ExpiresAt time.Time `gorm:"index"`
}

// BusPayload carries a cluster message too large for a NOTIFY payload.
type BusPayload struct {
	ID        string    `gorm:"primaryKey;size:32"`
	Data      string    `gorm:"type:text"`
	CreatedAt time.Time `gorm:"index"`
}

// ClusterSecret holds values every instance must share, such as the internal
// CA (its key sealed with the secret key).
type ClusterSecret struct {
	Name  string `gorm:"primaryKey;size:32"`
	Value string `gorm:"type:text"`
}

// HAJoinToken is a one-time token for joining a standby panel instance.
// Only the SHA-256 of the token is stored. It expires after 10 minutes and
// is consumed when the standby registers its WireGuard peer.
type HAJoinToken struct {
	ID         string     `gorm:"primaryKey;size:32"`
	TokenHash  string     `gorm:"size:64;uniqueIndex"`
	CreatedBy  string     `gorm:"size:64"`
	CreatedAt  time.Time  `gorm:"not null;index"`
	ExpiresAt  time.Time  `gorm:"not null;index"`
	UsedAt     *time.Time `gorm:"index"`
	UsedByWGIP string     `gorm:"size:64"`
}

// HAPeer is a WireGuard peer of this panel cluster (the other instance).
// The private keys never leave their host and are never stored here.
type HAPeer struct {
	WGIP      string     `gorm:"primaryKey;size:64" json:"wgIp"`
	Pubkey    string     `gorm:"size:64" json:"pubkey"`
	Endpoint  string     `gorm:"size:255" json:"endpoint"`
	Role      string     `gorm:"size:32" json:"role"`
	CreatedAt time.Time  `gorm:"not null" json:"createdAt"`
	LastSeen  *time.Time `json:"lastSeen"`
}
