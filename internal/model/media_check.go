package model

import "time"

// MediaCheckFeature is the agent capability for streaming/AI unlock
// checks (design docs/design/media-unlock-check.md).
const MediaCheckFeature = "media-check-v1"

// MediaCheckTimeout bounds one full check command (both families, five
// services each, serial requests with an 8s per-request cap). The panel
// reserves a little less for the command itself.
const MediaCheckTimeout = 90 * time.Second

// Media check statuses (design D1). Partial is Netflix-style "only the
// service's own originals play"; error means the response could not be
// classified (Detail carries the HTTP status summary).
const (
	MediaStatusFull        = "full"
	MediaStatusPartial     = "partial"
	MediaStatusBlocked     = "blocked"
	MediaStatusUnreachable = "unreachable"
	MediaStatusError       = "error"
)

// MediaServiceResult is one service's verdict for one address family.
type MediaServiceResult struct {
	Status string `json:"status"`
	Region string `json:"region,omitempty"` // ISO country code, empty when unknown
	Detail string `json:"detail,omitempty"` // short evidence (HTTP code, marker), for error/blocked
}

// MediaCheckResult is the agent's report for one address family.
type MediaCheckResult struct {
	Family     string                        `json:"family"` // v4 / v6
	ExitIP     string                        `json:"exitIp,omitempty"`
	Services   map[string]MediaServiceResult `json:"services"`
	CheckedAt  time.Time                     `json:"checkedAt"`
	DurationMs int64                         `json:"durationMs"`
}

// MediaServiceKeys is the canonical v1 service set, in display order.
var MediaServiceKeys = []string{"netflix", "disney", "youtube", "tiktok", "chatgpt"}
