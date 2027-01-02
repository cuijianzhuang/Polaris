package store

import (
	"encoding/json"
	"time"
)

// A bounded sweep resumes by fingerprint rather than by the 64-item history.
type CDNAddressCheckRuntime struct {
	Graph      string     `json:"graph,omitempty"`
	Cursor     string     `json:"cursor,omitempty"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	LastAt     *time.Time `json:"lastAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Total      int        `json:"total"`
	Checked    int        `json:"checked"`
	Failed     int        `json:"failed"`
	Partial    int        `json:"partial"`
	Error      string     `json:"error,omitempty"`
}

// CDNProfile is a reusable CDN configuration.
type CDNProfile struct {
	OriginMode              string         `gorm:"size:16" json:"originMode"` // empty/direct or tunnel (externally managed cloudflared)
	TunnelID                string         `gorm:"size:36" json:"tunnelId"`   // public UUID, never a connector token
	TunnelManaged           bool           `json:"tunnelManaged"`
	TunnelNodeID            string         `gorm:"size:32" json:"tunnelNodeId"`
	TunnelCredential        string         `json:"-"` // sealed, never copied into ConfigRevision
	TunnelCredentialVersion string         `gorm:"size:32" json:"-"`
	TunnelCredentialMode    string         `gorm:"size:16" json:"tunnelCredentialMode"`
	HasTunnelCredentials    bool           `gorm:"-" json:"hasTunnelCredentials"`
	Scheme                  string         `gorm:"size:8;not null;default:https" json:"scheme"` // client to CDN: http / https
	ID                      string         `gorm:"primaryKey;size:32" json:"id"`
	Name                    string         `gorm:"size:64;uniqueIndex" json:"name"`
	Provider                string         `gorm:"size:32" json:"provider"` // cloudflare / other
	OriginDomain            string         `gorm:"size:255" json:"originDomain"`
	TLSMode                 string         `gorm:"size:32" json:"tlsMode"` // full_strict / full / flexible
	Ports                   JSON[[]int]    `json:"ports"`
	PreferredIPs            JSON[[]string] `json:"preferredIps"`
	// PinnedHosts are manually retained public IPs and domains. Automatic
	// updates preserve them; subscriptions append them after the top N
	// automatic addresses. The field name is kept for API/backup compatibility.
	PinnedHosts            JSON[[]string]                     `json:"pinnedHosts"`
	BlockedHosts           JSON[[]string]                     `json:"blockedHosts"`
	StalePolicy            string                             `json:"stalePolicy"` // empty/source = URL fallback, keep = retain old reports
	AddressChecks          JSON[map[string]json.RawMessage]   `json:"-"`
	AddressFailures        JSON[map[string]CDNAddressFailure] `json:"-"`
	AddressCheckInterval   int                                `json:"addressCheckInterval"` // minutes; 0 disables scheduled transport checks
	AddressCheckNextAt     *time.Time                         `gorm:"index" json:"-"`
	AddressCheckLeaseUntil *time.Time                         `json:"-"`
	AddressCheckLeaseID    string                             `gorm:"size:32" json:"-"`
	AddressCheckRuntime    JSON[CDNAddressCheckRuntime]       `json:"-"`
	IPSourceURL            string                             `gorm:"size:500" json:"ipSourceUrl"`
	IPTopN                 int                                `json:"ipTopN"`
	ExpandPerIP            bool                               `json:"expandPerIp"`
	AutoDNS                bool                               `json:"autoDns"`
	CaddyFronting          bool                               `json:"caddyFronting"`
	APIToken               string                             `gorm:"size:500" json:"-"` // sealed
	HasToken               bool                               `gorm:"-" json:"hasToken"`
	// TokenSource: which Cloudflare token the profile uses — "profile"
	// (its own, from older versions), "cdn" (the CDN token set on the CDN
	// page), "dns" (falling back to the DNS token in 系统设置) or "".
	TokenSource   string     `gorm:"-" json:"tokenSource"`
	ZoneID        string     `gorm:"size:64" json:"zoneId"`
	LastRefreshAt *time.Time `json:"lastRefreshAt"`
	LastError     string     `gorm:"size:2000" json:"lastError"`
	// Speed-test points report their best IPs (CDNIPReport); StaleHours is
	// how long without a report before an alert (0 = 24).
	StaleHours   int  `json:"staleHours"`
	StaleAlerted bool `json:"-"`
	// NodeCheck has online nodes test each preferred IP; IPs no node can
	// reach are listed in BadIPs and left out of subscriptions.
	NodeCheck  bool                          `json:"nodeCheck"`
	BadIPs     JSON[[]string]                `json:"badIps"`
	PortChecks JSON[map[string]CDNPortCheck] `json:"portChecks"`
	CheckedAt  *time.Time                    `json:"checkedAt"`
	// CarrierSplit gives each subscriber the IPs that speed-test points on
	// the subscriber's carrier reported (see CDNIPReport.Carrier).
	RegionSplit  bool      `json:"regionSplit"`
	CarrierSplit bool      `json:"carrierSplit"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// CDNIPReport is the latest result a speed-test point sent for a CDN
// profile: its best IPs, ranked.
type CDNIPReport struct {
	Port      int                 `json:"port"` // 0 = legacy HTTPS/443 report
	Scheme    string              `gorm:"size:8" json:"scheme"`
	ProfileID string              `gorm:"primaryKey;size:32" json:"profileId"`
	Source    string              `gorm:"primaryKey;size:40" json:"source"` // e.g. "上海电信"
	Carrier   string              `gorm:"size:8" json:"carrier"`            // ct / cu / cm / "" (unknown)
	Region    string              `gorm:"size:16" json:"region"`
	At        time.Time           `json:"at"`
	IPs       JSON[[]CDNIPResult] `json:"ips"`
}

// CDNAddressFailure persists a scoped failure until a successful recheck.
type CDNAddressFailure struct {
	Fingerprint string    `json:"fingerprint"`
	At          time.Time `json:"at"`
}

// CDNPortCheck keeps reachability verdicts isolated by actual client port.
type CDNPortCheck struct {
	BadIPs    []string  `json:"badIps"`
	AllFailed bool      `json:"allFailed"`
	At        time.Time `json:"at"`
}

// CDNIPResult is one tested IP: average latency, packet loss (0–1) and,
// when the point ran a download test, its speed (MB/s) and the CDN data
// centre that served it (e.g. HKG).
type CDNIPResult struct {
	IP        string  `json:"ip"`
	LatencyMs float64 `json:"latencyMs"`
	Loss      float64 `json:"loss"`
	Speed     float64 `json:"speed,omitempty"`
	Colo      string  `json:"colo,omitempty"`
}

// APIToken lets scripts and plugins call the API without a login session.
// Only the SHA-256 of the token is stored; Scopes limit what it may call.
// PersonalCDNPool keeps manual choices separate from automatic measurements.
// Disabled addresses survive subsequent reports. Checks are specific to a port.
type PersonalCDNReportMeta struct {
	At     time.Time `json:"at"`
	Scheme string    `json:"scheme,omitempty"`
}

type PersonalCDNPool struct {
	StalePolicy    string                           `json:"stalePolicy,omitempty"`
	StaleHours     int                              `json:"staleHours,omitempty"`
	PortReports    map[string]PersonalCDNReportMeta `json:"portReports,omitempty"`
	EndpointChecks map[string]PersonalCDNCheck      `json:"endpointChecks,omitempty"`
	Disabled       []string                         `json:"disabled,omitempty"`
	Automatic      map[string][]string              `json:"automatic,omitempty"`
	Checks         map[string]PersonalCDNCheck      `json:"checks,omitempty"`
	ReportedAt     *time.Time                       `json:"reportedAt,omitempty"`
}

type PersonalCDNCheck struct {
	Fingerprint string    `json:"fingerprint,omitempty"`
	Partial     bool      `json:"partial,omitempty"`
	Failed      bool      `json:"failed,omitempty"`
	OK          bool      `json:"ok"`
	At          time.Time `json:"at"`
	Message     string    `json:"message"`
}
