package store

import "time"

// NodeLineAccess is one node's dedicated-line entry access control
// configuration (design: docs/design/line-node-access.md): the line
// provider's product API endpoint and its sealed key, mirroring the
// NodeProvider shape. The provider's own state (mode, province,
// whitelist) is never stored here — it is read live through the API
// on every view, so the panel can never drift from the provider.
type NodeLineAccess struct {
	NodeID    string    `gorm:"primaryKey;size:32" json:"nodeId"`
	APIURL    string    `gorm:"size:512" json:"apiUrl"`
	APIKey    string    `gorm:"type:text" json:"-"` // sealed
	Enabled   bool      `json:"enabled"`
	UpdatedAt time.Time `json:"updatedAt"`
}
