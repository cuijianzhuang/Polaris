package store

import (
	"time"

	"github.com/cuijianzhuang/polaris/internal/sub"
)

// SubTemplate is an editable rule template per subscription format.
type SubTemplate struct {
	Revision  uint64    `gorm:"not null;default:1" json:"revision"`
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	Format    string    `gorm:"size:16;index" json:"format"` // clash / singbox / surge
	Name      string    `gorm:"size:64" json:"name"`
	Content   string    `gorm:"type:text" json:"content"`
	IsDefault bool      `json:"isDefault"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// DNSProvider holds credentials for a DNS API used by domain bindings and DDNS.
type DNSProvider struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	Name      string    `gorm:"size:64;uniqueIndex" json:"name"`
	Kind      string    `gorm:"size:16" json:"kind"` // cloudflare / webhook
	Token     string    `gorm:"size:1000" json:"-"`  // sealed API token (cloudflare)
	Endpoint  string    `gorm:"size:500" json:"endpoint"`
	HasToken  bool      `gorm:"-" json:"hasToken"`
	CreatedAt time.Time `json:"createdAt"`
}

// DomainBinding points a DNS name at a node's IP and keeps it updated (DDNS).
type DomainBinding struct {
	ID         string `gorm:"primaryKey;size:32" json:"id"`
	NodeID     string `gorm:"size:32;index" json:"nodeId"`
	ProviderID string `gorm:"size:32;index" json:"providerId"`
	Domain     string `gorm:"size:255;uniqueIndex" json:"domain"`
	Family     string `gorm:"size:8" json:"family"` // ipv4 / ipv6 / dual
	// ManualIPv4 / ManualIPv6 pin the binding to fixed addresses
	// (a dedicated line's entry IP): a non-empty stack wins over the
	// node's observed public IP and is never rewritten by DDNS
	// follow. Both empty is the classic follow-the-node mode.
	ManualIPv4 string     `gorm:"size:64" json:"manualIPv4"`
	ManualIPv6 string     `gorm:"size:64" json:"manualIPv6"`
	Proxied    bool       `json:"proxied"`
	TTL        int        `json:"ttl"`
	Current    string     `gorm:"size:200" json:"current"` // last value written
	Status     string     `gorm:"size:16" json:"status"`   // pending / synced / error
	LastError  string     `gorm:"size:2000" json:"lastError"`
	SyncedAt   *time.Time `json:"syncedAt"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// SubSource is an upstream subscription URL or a list of manual node links,
// merged into subscription profiles by the conversion engine.
type SubSource struct {
	Revision   int64            `json:"revision"`
	HasURL     bool             `gorm:"-" json:"hasUrl"`
	HasContent bool             `gorm:"-" json:"hasContent"`
	URLHost    string           `gorm:"-" json:"urlHost"`
	ID         string           `gorm:"primaryKey;size:32" json:"id"`
	Name       string           `gorm:"size:64" json:"name"`
	Kind       string           `gorm:"size:8" json:"kind"` // url / manual
	URL        string           `gorm:"type:text" json:"-"`
	Content    string           `gorm:"type:text" json:"-"` // sealed manual: share links / YAML / JSON
	UserAgent  string           `gorm:"size:200" json:"userAgent"`
	Group      string           `gorm:"size:64" json:"group"`
	Enabled    bool             `json:"enabled"`
	RefreshMin int              `json:"refreshMin"`         // auto refresh interval (minutes), 0 = manual
	Cache      string           `gorm:"type:text" json:"-"` // last parsed nodes (JSON)
	NodeCount  int              `json:"nodeCount"`
	UserInfo   JSON[SubTraffic] `json:"userInfo"`
	FetchedAt  *time.Time       `json:"fetchedAt"`
	LastError  string           `gorm:"size:2000" json:"lastError"`
	SortOrder  int              `json:"sortOrder"`
	Remark     string           `gorm:"size:255" json:"remark"`
	CreatedAt  time.Time        `json:"createdAt"`
}

// SubTraffic mirrors the subscription-userinfo header.
type SubTraffic struct {
	Upload   int64 `json:"upload"`
	Download int64 `json:"download"`
	Total    int64 `json:"total"`
	Expire   int64 `json:"expire"` // unix seconds, 0 = none
}

// SubProfile combines panel nodes and sources into one published subscription.
type SubProfile struct {
	ProcessingGroups JSON[[]SubProcessingRef] `json:"processingGroups"`
	ID               string                   `gorm:"primaryKey;size:32" json:"id"`
	Name             string                   `gorm:"size:64;uniqueIndex" json:"name"`
	Token            string                   `gorm:"size:64;uniqueIndex" json:"token"`
	Enabled          bool                     `json:"enabled"`
	SourceIDs        JSON[[]string]           `json:"sourceIds"`
	PanelUserID      string                   `gorm:"size:32;index" json:"panelUserId"` // include this user's panel nodes
	ViewGroups       JSON[[]string]           `json:"viewGroups"`                       // ordered SubViewGroup ids (execution lives with the profile pipeline)
	Operators        JSON[[]sub.Operator]     `json:"operators"`                        // empty = global default chain
	UseGlobalOps     bool                     `json:"useGlobalOps"`
	Templates        JSON[map[string]string]  `json:"templates"`                // format -> sub template id
	Converter        string                   `gorm:"size:16" json:"converter"` // "" = global setting, builtin, external
	Backend          string                   `gorm:"size:500" json:"backend"`  // external backend override
	BackendConfig    string                   `gorm:"size:1000" json:"backendConfig"`
	Scheme           string                   `gorm:"size:1000" json:"scheme"` // rule scheme: "" = global, "none", preset id or ini URL
	SkipCert         *bool                    `json:"skipCert"`                // nil = global setting
	ForceUDP         *bool                    `json:"forceUdp"`
	Downloads        int64                    `json:"downloads"`
	Remark           string                   `gorm:"size:255" json:"remark"`
	CreatedAt        time.Time                `json:"createdAt"`
	UpdatedAt        time.Time                `json:"updatedAt"`
}
