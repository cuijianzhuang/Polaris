package store

import (
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

type APIToken struct {
	CDNUserID string `gorm:"size:32;index" json:"cdnUserId,omitempty"`

	ID       string `gorm:"primaryKey;size:32" json:"id"`
	Name     string `gorm:"size:64" json:"name"`
	PluginID string `gorm:"size:64;index" json:"pluginId,omitempty"` // set for a plugin's own token
	// A CDN speed-test point's token may only report for this profile and
	// under this source name (set when the panel pairs the point).
	CDNProfileID string         `gorm:"size:32;index" json:"cdnProfileId,omitempty"`
	CDNPort      int            `json:"cdnPort,omitempty"`
	CDNRegion    string         `gorm:"size:16" json:"cdnRegion,omitempty"`
	CDNSource    string         `gorm:"column:cdn_source;size:40" json:"cdnSource,omitempty"`
	Hash         string         `gorm:"size:64;uniqueIndex" json:"-"`
	Prefix       string         `gorm:"size:16" json:"prefix"` // first characters, to recognise a token
	Scopes       JSON[[]string] `json:"scopes"`
	CreatedBy    string         `gorm:"size:64" json:"createdBy"`
	CreatedAt    time.Time      `json:"createdAt"`
	LastUsedAt   *time.Time     `json:"lastUsedAt"`
	LastIP       string         `gorm:"size:64" json:"lastIp"`
	ExpiresAt    *time.Time     `json:"expiresAt"`
}

// Plugin is an installed third-party plugin: an outside service described
// by its manifest, with its own API token and event webhook.
type Plugin struct {
	ID         string     `gorm:"primaryKey;size:64" json:"id"` // the manifest id
	Name       string     `gorm:"size:64" json:"name"`
	Version    string     `gorm:"size:32" json:"version"`
	BaseURL    string     `gorm:"size:1024" json:"baseUrl"`
	Manifest   string     `json:"-"`                        // the manifest as fetched (JSON)
	Settings   string     `json:"-"`                        // JSON object; secret values sealed
	Secret     string     `gorm:"size:255" json:"-"`        // sealed; signs calls to the plugin and page tokens
	TokenID    string     `gorm:"size:32" json:"tokenId"`   // its API token
	WebhookID  string     `gorm:"size:32" json:"webhookId"` // its event webhook
	Enabled    bool       `json:"enabled"`
	Status     string     `gorm:"size:16" json:"status"` // online / offline / manual (handshake not done)
	LastSeenAt *time.Time `json:"lastSeenAt"`
	LastError  string     `gorm:"size:512" json:"lastError"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// Webhook sends events to an outside URL: signed JSON for plugins, or a
// text message for chat tools (discord, slack, wecom, dingtalk, feishu).
type Webhook struct {
	ID         string         `gorm:"primaryKey;size:32" json:"id"`
	Name       string         `gorm:"size:64" json:"name"`
	URL        string         `gorm:"size:1024" json:"url"`
	Format     string         `gorm:"size:16" json:"format"` // json / discord / slack / wecom / dingtalk / feishu
	Secret     string         `gorm:"size:255" json:"-"`     // sealed; JSON signing key or the robot's signing secret
	Events     JSON[[]string] `json:"events"`                // empty = every event; "user.*" = a prefix
	Enabled    bool           `json:"enabled"`
	PluginID   string         `gorm:"size:64;index" json:"pluginId,omitempty"`
	LastStatus string         `gorm:"size:16" json:"lastStatus"`
	LastAt     *time.Time     `json:"lastAt"`
	CreatedAt  time.Time      `json:"createdAt"`
}

// WebhookDelivery is one event sent (or to be sent) to one webhook.
type WebhookDelivery struct {
	ID          string     `gorm:"primaryKey;size:32" json:"id"`
	WebhookID   string     `gorm:"size:32;index" json:"webhookId"`
	EventID     string     `gorm:"size:40" json:"eventId"`
	Type        string     `gorm:"size:64" json:"type"`
	Payload     string     `json:"payload"`
	Status      string     `gorm:"size:16;index" json:"status"` // pending / sending / success / failed
	Attempts    int        `json:"attempts"`
	NextAt      time.Time  `gorm:"index" json:"nextAt"`
	LastCode    int        `json:"lastCode"`
	LastError   string     `gorm:"size:512" json:"lastError"`
	LastAt      *time.Time `json:"lastAt"`
	DeliveredAt *time.Time `json:"deliveredAt"`
	CreatedAt   time.Time  `gorm:"index" json:"createdAt"`
}

// IdempotencyKey remembers the answer to a write sent with an
// Idempotency-Key header, so a retried call (a payment callback delivered
// twice) is not applied twice. User-command changes and their responses are
// committed in the same transaction. Records are kept for a day.
type IdempotencyKey struct {
	Key         string    `gorm:"primaryKey;size:200"`         // digest of stable caller, method, resource and header
	RequestHash string    `gorm:"size:64;not null;default:''"` // normalized query and request body
	Status      int       `json:"status"`
	Body        []byte    `json:"-"`
	CreatedAt   time.Time `gorm:"index"`
}

// DNSConfig is the resolver config for every node (Scope "*") or one node.
// Mode: global "on" / "off"; per node "inherit" / "custom" / "off".
type DNSConfig struct {
	Scope     string              `gorm:"primaryKey;size:32" json:"scope"`
	Mode      string              `gorm:"size:16" json:"mode"`
	Spec      JSON[model.DNSSpec] `json:"spec"`
	UpdatedAt time.Time           `json:"updatedAt"`
}

// RuleSet is a named list of domains and IP ranges that routing rules and DNS
// servers refer to by tag. With SourceURL the panel refreshes the entries
// from a remote list daily and every node gets the result.
type RuleSet struct {
	ID            string         `gorm:"primaryKey;size:32" json:"id"`
	Tag           string         `gorm:"size:64;uniqueIndex" json:"tag"`
	Name          string         `gorm:"size:64" json:"name"`
	Remark        string         `gorm:"size:255" json:"remark"`
	SourceURL     string         `gorm:"size:512" json:"sourceUrl"`
	Domain        JSON[[]string] `json:"domain"`
	DomainSuffix  JSON[[]string] `json:"domainSuffix"`
	DomainKeyword JSON[[]string] `json:"domainKeyword"`
	IPCIDR        JSON[[]string] `json:"ipCidr"`
	FetchedAt     *time.Time     `json:"fetchedAt"`
	FetchError    string         `gorm:"size:500" json:"fetchError"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}
