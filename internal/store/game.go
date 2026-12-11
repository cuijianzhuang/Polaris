package store

import "time"

// Game acceleration (design docs/design/game-acceleration.md): a service
// type layered on the existing node / user / plan system. Batch 1 lands
// the data model and the entitlement only — spec delivery, metering and
// the portal/admin pages arrive in later batches.

// GameEntitlement is what a plan grants for game acceleration; users hold
// a copy, applied with the plan. The shape mirrors ForwardEntitlement,
// with one deliberate difference: a single entitlement carries one of two
// billing modes (D4), and only the active mode's quota field is judged.
//
// Field, column and JSON names follow the design's D4 table verbatim.
type GameEntitlement struct {
	// GameBillingMode selects the billing mode: "time" sells a pool of
	// seconds, "traffic" sells a pool of bytes; "" = the plan carries no
	// game entitlement at all.
	GameBillingMode string `gorm:"size:16" json:"game_billing_mode"`
	// GameDevices caps the devices that may fetch the game config;
	// 0 = follow the account DeviceLimit (itself 0 = unlimited).
	GameDevices int `json:"game_devices"`
	// GameServices lists the game / region keys the entitlement covers;
	// empty = every service.
	GameServices JSON[[]string] `json:"game_services"`
	// GameTraffic is the per-period byte quota (traffic mode);
	// 0 = no traffic quota.
	GameTraffic int64 `json:"game_traffic"`
	// GameTimeLimitSec is the total usable seconds (time mode);
	// 0 = no time quota.
	GameTimeLimitSec int64 `json:"game_time_limit_sec"`
	// GameUnlimited marks the unlimited tier: the active mode's quota
	// field is not judged. A bool of its own rather than a -1 / 0 magic
	// value in the quota fields.
	GameUnlimited bool `json:"game_unlimited"`
}

// HasGame reports whether the entitlement grants any game acceleration.
func (e *GameEntitlement) HasGame() bool { return e.GameBillingMode != "" }

// NodeGame is a node's game-acceleration role (design D1): which
// Hysteria2 inbound carries game traffic and which game / region keys
// the node serves. One row per node; absence means the node takes no
// part. This is configuration, not runtime state. The exit region is
// the node's own Region / Flag and is not repeated here.
type NodeGame struct {
	NodeID  string `gorm:"primaryKey;size:64" json:"nodeId"`
	Enabled bool   `json:"enabled"`
	// LineType is display metadata only (iplc / iepl / ix / bgp): it
	// explains the line to users picking a node, it never changes
	// forwarding behaviour.
	LineType  string         `gorm:"size:16" json:"lineType"`
	InboundID string         `gorm:"size:64" json:"inboundId"`
	Services  JSON[[]string] `json:"services"`
	// Disabled is the per-node master switch: while true the node
	// serves no game identity and appears in no game config; ordinary
	// proxy inbounds are unaffected.
	Disabled  bool      `json:"disabled"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// GameTrafficDay is one day of game-mode traffic attributed to a user
// on a node (traffic billing mode's ledger and reconciliation source,
// design §5). Fold writes land in batch 5; the table ships now so the
// model is complete with the entitlement.
type GameTrafficDay struct {
	UserID string `gorm:"primaryKey;size:64" json:"userId"`
	Day    string `gorm:"primaryKey;size:10" json:"day"` // 2006-01-02, server-local
	NodeID string `gorm:"primaryKey;size:64" json:"nodeId"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
}
