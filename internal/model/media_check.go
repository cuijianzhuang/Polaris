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
	// Via carries the through-the-unlock-backend verdicts (v4 only,
	// design dns-unlock F1): per service, the same checkers run with
	// traffic pinned through the service's unlock backend.
	Via       map[string]MediaServiceResult `json:"via,omitempty"`
	ViaExitIP string                        `json:"viaExitIp,omitempty"`
}

// MediaViaTarget tells the agent where one service's unlock backend
// lives for a via-path check.
type MediaViaTarget struct {
	Service  string `json:"service"`
	Host     string `json:"host"` // backend egress IP (dial :443 here)
	DNS      string `json:"dns"`  // backend steering resolver host:port
	ExpectIP string `json:"expectIp,omitempty"`
	// Family selects the via path's address family ("v6" for IPv6
	// backends; empty means v4).
	Family string `json:"family,omitempty"`
	// Mode "proxy" checks through the backend's SOCKS proxy instead
	// of its resolver+SNI egress (appendix 5); Proxy* then apply.
	// ProbeURL is the generic probe endpoint for admin-registered
	// custom services (no built-in checker); empty for built-ins.
	ProbeURL  string `json:"probeUrl,omitempty"`
	Mode      string `json:"mode,omitempty"`
	ProxyHost string `json:"proxyHost,omitempty"`
	ProxyPort int    `json:"proxyPort,omitempty"`
	ProxyUser string `json:"proxyUser,omitempty"`
	ProxyPass string `json:"proxyPass,omitempty"`
}

// MediaServiceKeys is the canonical v1 service set, in display order.
var MediaServiceKeys = []string{"netflix", "disney", "youtube", "tiktok", "chatgpt", "bilibili", "hbo"}
