package store

import (
	"encoding/json"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// Node is one managed server running an agent.
type Node struct {
	ID            string         `gorm:"primaryKey;size:32" json:"id"`
	Name          string         `gorm:"size:64;uniqueIndex" json:"name"`
	Address       string         `gorm:"size:255" json:"address"` // public host/IP used in subscriptions
	Domain        string         `gorm:"size:255" json:"domain"`  // optional, for ACME and {node.domain}
	Region        string         `gorm:"size:64" json:"region"`
	Flag          string         `gorm:"size:8" json:"flag"` // ISO country code for emoji flags
	Lat           *float64       `json:"lat"`                // optional map position, degrees; both or neither
	Lng           *float64       `json:"lng"`
	Labels        JSON[[]string] `json:"labels"`
	AgentVersion  string         `gorm:"size:32" json:"agentVersion"`
	AgentFeatures JSON[[]string] `json:"agentFeatures"`
	Arch          string         `gorm:"size:16" json:"arch"`               // agent GOARCH, "" until a new agent reports it
	Status        string         `gorm:"size:16;index" json:"status"`       // pending / online / offline / syncing / error
	StatusHidden  bool           `gorm:"default:false" json:"statusHidden"` // left off the public status page
	// OwnerID is the portal user who brought this node ("" = the admin's
	// own node). User-owned nodes serve only their owner's accounts.
	OwnerID string `gorm:"size:32;index" json:"ownerId"`
	// ReviewState gates user-owned nodes: pending / approved / rejected.
	// "" = not applicable (admin nodes and pre-existing rows count as
	// approved). Unapproved user nodes receive no configuration.
	ReviewState string `gorm:"size:16" json:"reviewState"`
	// DisplayName is the owner-chosen name of a user-owned node. Their
	// internal Name is generated ("un-<id>") because Name is globally
	// unique and two users may well pick the same display name.
	DisplayName string `gorm:"size:64" json:"displayName"`
	// PublicName is the name the public service status page shows for an
	// admin node; "" falls back to Name there. The snapshot never carries
	// the internal Name alongside it.
	PublicName   string              `gorm:"size:64" json:"publicName"`
	ProbeMode    string              `gorm:"size:16" json:"probeMode"` // empty/inherit, custom, off
	ProbeTargets JSON[[]ProbeTarget] `json:"-"`                        // independent targets; never expose addresses in node/public views
	LastSeen     *time.Time          `json:"lastSeen"`
	DesiredRev   int64               `json:"desiredRev"`
	AppliedRev   int64               `json:"appliedRev"`
	LastError    string              `gorm:"size:2000" json:"lastError"`
	DefaultCore  model.CoreType      `gorm:"size:16" json:"defaultCore"`
	TrafficRate  float64             `gorm:"default:1" json:"trafficRate"` // billing multiplier
	System       JSON[SystemInfo]    `json:"system"`
	TokenHash    string              `gorm:"size:64;index" json:"-"`
	TokenExpires *time.Time          `json:"-"`
	CertSerial   string              `gorm:"size:64" json:"-"`
	Revoked      bool                `json:"revoked"`
	SortOrder    int                 `json:"sortOrder"`
	DDNS         bool                `json:"ddns"`       // follow the agent-detected public IP
	NoFirewall   bool                `json:"noFirewall"` // don't let the agent manage host firewall ports
	// XrayAccessLog opts this node into destination-shape collection via
	// the xray access log (design §4.2/D4): off by default because the
	// log is bulky on busy nodes and holds every user's destinations on
	// local disk. Only meaningful on nodes running an xray core.
	XrayAccessLog bool       `json:"xrayAccessLog"`
	PublicIPv4    string     `gorm:"size:64" json:"publicIpv4"`
	PublicIPv6    string     `gorm:"size:64" json:"publicIpv6"`
	IPChangedAt   *time.Time `json:"ipChangedAt"`
	// Level is the tier a group needs to reach this node (0 = not tiered:
	// only explicit grants apply).
	Level int `json:"level"`
	// Line is the node's line label (普通 / BGP / CN2 GIA / IEPL / IPLC /
	// ...), shown next to the node name in the panel and appended to
	// subscription node names (or placed via the {line} template var).
	Line string `gorm:"size:32" json:"line"`
	// Server traffic: what the host's NICs moved this billing cycle, against
	// the provider's monthly allowance. NetMode decides what counts: "sum"
	// (up + down, default), "up", "down" or "max".
	NetLimit          int64      `json:"netLimit"` // bytes per cycle, 0 = unlimited
	NetMode           string     `gorm:"size:8" json:"netMode"`
	NetResetDay       int        `json:"netResetDay"` // day of month the cycle restarts, 0 = never
	NetWarnPct        int        `json:"netWarnPct"`  // alert at this share of the limit, 0 = 80
	NetOffset         int64      `json:"netOffset"`   // added to the counted total (calibration)
	NetRx             int64      `json:"netRx"`       // received this cycle
	NetTx             int64      `json:"netTx"`       // sent this cycle
	NetCycleStart     *time.Time `json:"netCycleStart"`
	NetWarned         int        `json:"netWarned"` // 1 = threshold alert sent, 2 = over-limit alert sent
	NetLastRx         uint64     `json:"-"`         // last reported NIC counters
	NetLastTx         uint64     `json:"-"`
	NetBaseline       bool       `json:"-"`
	NetEpoch          string     `gorm:"size:64" json:"-"`
	NetBootID         string     `gorm:"size:64" json:"-"`
	NetSampleUptime   uint64     `json:"-"`
	NetObservedAt     *time.Time `json:"-"`
	NetBaselineAt     *time.Time `json:"-"`
	NetBaselineReason string     `gorm:"size:32" json:"-"`
	NetLastGapAt      *time.Time `json:"-"` // receipt of the first accepted sample after a long gap
	NetLastGapSeconds int64      `json:"-"`
	// RelayFor declares externally configured relay targets for diagnostics.
	// Managed chains are derived separately; this never configures forwarding
	// or turns this node's observed client addresses into relay addresses.
	RelayFor  JSON[[]string] `json:"relayFor,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
}

// SystemInfo is the latest heartbeat snapshot of a node.
type SystemInfo struct {
	CPU      float64 `json:"cpu"`
	Mem      float64 `json:"mem"`
	RxBps    uint64  `json:"rxBps"`
	TxBps    uint64  `json:"txBps"`
	Uptime   uint64  `json:"uptime"`
	Load1    float64 `json:"load1"`
	Hostname string  `json:"hostname"`
	// Reported by agents from this release on; zero before.
	Disk      float64 `json:"disk,omitempty"`
	MemTotal  uint64  `json:"memTotal,omitempty"`
	DiskTotal uint64  `json:"diskTotal,omitempty"`
	Cores     uint32  `json:"cores,omitempty"`
	OS        string  `json:"os,omitempty"`
	// Probe metrics added later still; zero from older agents.
	Load5     float64 `json:"load5,omitempty"`
	Load15    float64 `json:"load15,omitempty"`
	Swap      float64 `json:"swap,omitempty"`
	SwapTotal uint64  `json:"swapTotal,omitempty"`
	Processes uint32  `json:"processes,omitempty"`
	TCPConns  uint32  `json:"tcpConns,omitempty"`
	UDPConns  uint32  `json:"udpConns,omitempty"`
}

// Core is a core instance installed (or desired) on a node.
type Core struct {
	ID                string                   `gorm:"primaryKey;size:32" json:"id"`
	NodeID            string                   `gorm:"size:32;uniqueIndex:idx_core_node_type" json:"nodeId"`
	Type              model.CoreType           `gorm:"size:16;uniqueIndex:idx_core_node_type" json:"type"`
	Version           string                   `gorm:"size:32" json:"version"`
	Status            string                   `gorm:"size:16" json:"status"` // running / stopped / installing / error
	PID               int                      `gorm:"column:pid" json:"pid"`
	IsDefault         bool                     `json:"isDefault"`
	StartedAt         *time.Time               `json:"startedAt"`
	Error             string                   `gorm:"size:2000" json:"error"`
	InstalledVersions JSON[[]string]           `json:"installedVersions"`
	RunningVersion    string                   `gorm:"size:32" json:"runningVersion"` // version the agent reports running
	PrevVersion       string                   `gorm:"size:32" json:"prevVersion"`    // version before the last switch (rollback target)
	NoUserTraffic     bool                     `json:"noUserTraffic"`                 // core reports no per-user traffic (official sing-box)
	DestStats         bool                     `json:"destStats"`                     // core on this node produces destination-shape aggregates (design §5.2)
	TrafficMeter      JSON[model.TrafficMeter] `json:"trafficMeter"`
	Inbounds          int                      `gorm:"-" json:"inbounds"`
	CreatedAt         time.Time                `json:"createdAt"`
	UpdatedAt         time.Time                `json:"updatedAt"`
}

// Inbound is the persisted form of model.Inbound.
type Inbound struct {
	ID        string                    `gorm:"primaryKey;size:32" json:"id"`
	NodeID    string                    `gorm:"size:32;index;uniqueIndex:idx_inbound_node_tag" json:"nodeId"`
	Core      model.CoreType            `gorm:"size:16" json:"core"`
	Tag       string                    `gorm:"size:64;uniqueIndex:idx_inbound_node_tag" json:"tag"`
	Listen    string                    `gorm:"size:64" json:"listen"`
	Port      int                       `json:"port"`
	Protocol  JSON[model.ProtocolSpec]  `json:"protocol"`
	Transport JSON[model.TransportSpec] `json:"transport"`
	Security  JSON[model.SecuritySpec]  `json:"security"`
	Sniffing  JSON[model.SniffSpec]     `json:"sniffing"`
	Extra     json.RawMessage           `gorm:"type:text;serializer:rawjson" json:"extra,omitempty"`
	Enabled   bool                      `json:"enabled"`
	// DispatchBlock is the spec builder's latest verdict on why this
	// inbound is NOT being dispatched to its node ("" = dispatched, or
	// never evaluated). It holds a machine-readable code the UI turns
	// into a localised reason: "feature:<agent-feature>" when the node
	// does not advertise a required capability, or a material code
	// ("cert" / "psk" / "tlskey" / "protocol") for a VPN inbound whose
	// key material is missing (see panel.vpnDispatchBlock). Only VPN
	// core inbounds are ever blocked today.
	DispatchBlock      string                   `gorm:"size:80" json:"dispatchBlock,omitempty"`
	TemplateID         string                   `gorm:"size:32;index" json:"templateId,omitempty"`
	TemplateItemKey    string                   `gorm:"size:64" json:"templateItemKey,omitempty"` // which template item generated it
	OverriddenFields   JSON[[]string]           `json:"overriddenFields"`
	ServiceOnly        bool                     `json:"serviceOnly"`                    // internal service inbound, hidden from subscriptions
	RelayOnly          bool                     `gorm:"default:false" json:"relayOnly"` // publication policy; keep only relay endpoints
	OutboundIPStrategy model.OutboundIPStrategy `gorm:"size:24" json:"outboundIPStrategy"`
	RelayAccess        JSON[RelayAccessPolicy]  `json:"relayAccess"`
	OutboundTag        string                   `gorm:"size:64" json:"outboundTag"` // route all traffic of this inbound to an outbound
	SpeedLimitMbps     int                      `json:"speedLimitMbps"`             // port bandwidth cap on the node (tc), 0 = none
	Remark             string                   `gorm:"size:255" json:"remark"`
	// MuxGroupID: the SNI mux group this inbound belongs to ("" = it owns
	// its port itself). Members share the group's public port.
	MuxGroupID string    `gorm:"size:32;index" json:"muxGroupId,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// MuxGroup is one SNI mux group on a node: the agent listens on Port and
// passes TLS connections through to member inbounds (Inbound.MuxGroupID)
// by ClientHello SNI. Unmatched traffic follows the fallback: a member
// inbound (FallbackKind "member", FallbackInboundID) or an external
// host:port (FallbackKind "external", FallbackTarget).
type MuxGroup struct {
	ID     string `gorm:"primaryKey;size:32" json:"id"`
	NodeID string `gorm:"size:32;index;uniqueIndex:idx_muxgroup_node_port" json:"nodeId"`
	Name   string `gorm:"size:64" json:"name"`
	Listen string `gorm:"size:64" json:"listen"` // "" = all interfaces
	Port   int    `gorm:"uniqueIndex:idx_muxgroup_node_port" json:"port"`
	// FallbackKind: "" (drop) / "member" / "external".
	FallbackKind      string    `gorm:"size:16" json:"fallbackKind"`
	FallbackInboundID string    `gorm:"size:32" json:"fallbackInboundId,omitempty"`
	FallbackTarget    string    `gorm:"size:255" json:"fallbackTarget,omitempty"` // host:port
	Enabled           bool      `json:"enabled"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type RelayAccessPolicy struct {
	Enabled         bool                `json:"enabled"`
	ProxyProtocol   int                 `json:"proxyProtocol"`
	SourceOverrides map[string][]string `json:"sourceOverrides,omitempty"`
}

// User is a panel user with quota.
type User struct {
	ID       string `gorm:"primaryKey;size:32" json:"id"`
	Username string `gorm:"size:64;uniqueIndex" json:"username"`
	UUID     string `gorm:"size:36;uniqueIndex" json:"uuid"`
	Password string `gorm:"size:64" json:"password"`
	SSSeed   string `gorm:"size:64" json:"-"`
	// VPN credentials (design vpn-protocols D3): an independent,
	// recoverable credential pair for the IKEv2 / L2TP protocols,
	// whose servers cannot verify the one-way login password hash.
	// VPNPasswordEnc is Box-sealed; both empty = VPN not provisioned.
	// Uniqueness of VPNUsername is enforced by the panel (a unique
	// index would reject the many empty values).
	VPNUsername    string `gorm:"size:64;index" json:"vpnUsername,omitempty"`
	VPNPasswordEnc string `gorm:"size:255" json:"-"`
	// OpenVPN TOTP second factor (ovpn-totp): the user's authenticator
	// seed for certificate+password inbounds that require it. Both
	// fields are Box-sealed like VPNPasswordEnc. VPNTOTPPendingEnc
	// holds a seed the user generated in the portal but has not yet
	// proven with a valid code — it authenticates nothing until
	// VPNTOTPEnabled flips, at which point the pending seed moves to
	// VPNTOTPSecretEnc and the old seed stops working immediately.
	VPNTOTPSecretEnc  string `gorm:"column:vpn_totp_secret_enc;size:255" json:"-"`
	VPNTOTPPendingEnc string `gorm:"column:vpn_totp_pending_enc;size:255" json:"-"`
	VPNTOTPEnabled    bool   `gorm:"column:vpn_totp_enabled" json:"vpnTotpEnabled"`
	// OVPNModeOverride is the user's per-user OpenVPN auth mode
	// override (ovpn-auth-batch2): "" follows the inbound mode,
	// "certonly" / "certpass" override it for this user (see
	// model.ProtocolSpec.EffectiveOVPNMode; a certonly override
	// never bypasses an inbound's TOTP requirement).
	OVPNModeOverride string     `gorm:"column:ovpn_mode_override;size:16" json:"ovpnModeOverride,omitempty"`
	TrafficLimit     int64      `json:"trafficLimit"` // bytes, 0 = unlimited
	UsedUp           int64      `json:"usedUp"`
	UsedDown         int64      `json:"usedDown"`
	ExpireAt         *time.Time `gorm:"index:idx_users_status_expire,priority:2" json:"expireAt"`
	// ExpireAfterDays starts the validity period on first use (ExpireAt is
	// set when traffic is first seen).
	ExpireAfterDays int    `json:"expireAfterDays"`
	IPLimit         int    `json:"ipLimit"`
	Status          string `gorm:"size:16;index:idx_users_status_expire,priority:1" json:"status"` // active / limited / expired / disabled
	SubToken        string `gorm:"size:64;uniqueIndex" json:"subToken"`
	ResetPolicy     string `gorm:"size:16;index" json:"resetPolicy"` // none / daily / weekly / monthly / cycle
	ResetDay        int    `json:"resetDay"`                         // weekday 1-7 (weekly), day of month (monthly), days (cycle)
	// RenewDays auto-renews an expired account: expiry moves on by this many
	// days and traffic starts over, at most RenewMax times (0 = no cap).
	RenewDays  int `json:"renewDays"`
	RenewMax   int `json:"renewMax"`
	RenewCount int `json:"renewCount"`
	// DeviceLimit caps the client devices (HWID sent with subscription
	// requests) that may fetch the subscription; 0 = unlimited.
	DeviceLimit int `json:"deviceLimit"`
	// SpeedUpMbps / SpeedDownMbps cap the user's bandwidth on each node
	// (0 = use the groups' plan; a user in no limited group is unlimited).
	SpeedUpMbps   int            `json:"speedUpMbps"`
	SpeedDownMbps int            `json:"speedDownMbps"`
	LastSubAt     *time.Time     `json:"lastSubAt"`
	LastSubUA     string         `gorm:"size:255" json:"lastSubUa"`
	LastResetAt   *time.Time     `json:"lastResetAt"`
	OnlineAt      *time.Time     `json:"onlineAt"`
	BannedUntil   *time.Time     `gorm:"index" json:"bannedUntil"`
	OnlineIPs     JSON[[]string] `json:"onlineIps"`
	// OnlineDevices is what is connected right now, filled per request from
	// the panel's live reports (never stored).
	OnlineDevices []OnlineDevice `gorm:"-" json:"onlineDevices"`
	// OnlineNodes contains only nodes with fresh per-user source reports.
	// Relay relationships are configuration/evidence, never inferred client identities.
	OnlineNodes []OnlineNode `gorm:"-" json:"onlineNodes"`
	// Live report metadata. Counts and timestamps never come from stored IPs.
	OnlineIPState  string     `gorm:"-" json:"onlineIpState,omitempty"`
	OnlineIPSeenAt *time.Time `gorm:"-" json:"onlineIpSeenAt,omitempty"`
	OnlineIPCount  *int       `gorm:"-" json:"onlineIpCount,omitempty"`
	// OwnNodes / OwnPendingNodes count the user's own brought-in nodes
	// (user-nodes feature), filled per request by the admin user list.
	OwnNodes        int `gorm:"-" json:"ownNodes"`
	OwnPendingNodes int `gorm:"-" json:"ownPendingNodes"`
	// ExtraTraffic is the part of TrafficLimit added by traffic packs this
	// period; it goes when the period ends (traffic reset or a new period).
	ExtraTraffic int64 `json:"extraTraffic"`
	// PlanID is the user's current plan (a Group with Plan set), "" = none.
	PlanID     string `gorm:"size:32;index" json:"planId"`
	IsService  bool   `gorm:"index" json:"isService"`      // chain service account
	TelegramID int64  `gorm:"index" json:"telegramId"`     // bound Telegram chat
	Email      string `gorm:"size:254;index" json:"email"` // lower case; "" = none
	// PasswordHash is the sign-in password (bcrypt) for the user center
	// and the member panel. It is strictly separate from Password above —
	// that one is the subscription/core credential handed to proxy cores
	// — and the two must never be copied into each other. "" = the user
	// has no password sign-in.
	PasswordHash string `gorm:"size:100" json:"-"`
	// HasLoginPassword mirrors PasswordHash != "" for the admin user
	// editor; the hash itself never leaves the server.
	HasLoginPassword bool `gorm:"-" json:"hasLoginPassword,omitempty"`
	// GitHubID / GitHubLogin are the bound GitHub account for sign-in
	// (identity batch 2), mirroring the Admin fields of the same name
	// but a separate namespace: lookups never cross the two tables.
	// 0 = unbound.
	GitHubID    int64  `gorm:"index" json:"-"`
	GitHubLogin string `gorm:"size:64" json:"githubLogin"`
	// HasGitHub mirrors GitHubID != 0 for the admin user editor; the
	// id itself never leaves the server.
	HasGitHub bool `gorm:"-" json:"hasGithub,omitempty"`
	// PasskeyCount / SSOCount are the user's registered passkeys and
	// SSO bindings (identity batch 3), filled for the admin user
	// editor's sign-in methods overview; the credentials themselves
	// live in user_passkeys / user_sso_bindings and never leave.
	PasskeyCount int    `gorm:"-" json:"passkeyCount,omitempty"`
	SSOCount     int    `gorm:"-" json:"ssoCount,omitempty"`
	AvatarURL    string `gorm:"-" json:"avatarURL,omitempty"`
	// SelfService marks an account the shop created for its buyer: the buyer
	// may rename it (Telegram /rename, user center) when the shop allows it.
	SelfService bool `json:"selfService"`
	// CDNCarrier is the carrier the user picked for CDN preferred IPs
	// (ct / cu / cm); "" detects it from the subscription request.
	CDNCarrier   string                           `gorm:"size:8" json:"cdnCarrier"`
	CDNRegion    string                           `gorm:"size:16" json:"cdnRegion"`
	CDNPreferred JSON[map[string][]string]        `json:"-"`
	CDNPool      JSON[map[string]PersonalCDNPool] `json:"-"`
	RenamedAt    *time.Time                       `json:"-"` // last self-service rename
	WarnedUsage  bool                             `json:"-"` // traffic warning scheduled this cycle
	WarnedExpire *time.Time                       `json:"-"`
	Remark       string                           `gorm:"size:255" json:"remark"`
	// Self-service port forwarding, set from the plan (professional
	// edition): FwdUsed counts this period's forwarded traffic, FwdCapped
	// records that FwdTraffic was reached (the rules are then withheld).
	ForwardEntitlement
	FwdUsed   int64 `json:"fwdUsed"`
	FwdCapped bool  `json:"fwdCapped"`
	// FwdSource says who owns the entitlement above: "" = none,
	// "plan" = written by a plan application (managed by the plan),
	// "grant" = granted directly by an admin (user-relay-quota D2).
	FwdSource string `gorm:"size:8" json:"fwdSource"`
	// FwdResetDay is the forwarding quota's own monthly reset day:
	// 0 = it resets with the account cycle, 1–28 = independently.
	FwdResetDay int `json:"fwdResetDay"`
	// FwdExpireAt is the forwarding quota's own expiry: nil = it follows
	// the account expiry; when set, the earlier of the two stops service.
	FwdExpireAt *time.Time `gorm:"index" json:"fwdExpireAt"`
	// FwdLastResetAt is the last independent forwarding reset; only used
	// while FwdResetDay > 0.
	FwdLastResetAt *time.Time `json:"-"`
	// Game acceleration entitlement (a copy of the plan's, or a direct
	// grant) and its runtime counters. The game quota is a pool of its
	// own: exhausting it never touches the account's traffic or status.
	GameEntitlement
	GameUsed        int64 `json:"game_used"`
	GameTimeUsedSec int64 `json:"game_time_used_sec"`
	// GameCapped records that the traffic quota was reached (the game
	// identity is then withheld, batch 2/5).
	GameCapped bool `json:"game_capped"`
	// GameSource says who owns the entitlement above: "" = none,
	// "plan" = written by a plan application, "grant" = granted
	// directly by an admin.
	GameSource string `gorm:"size:8" json:"game_source"`
	// GameResetDay is the game quota's own monthly reset day:
	// 0 = it resets with the account cycle, 1–28 = independently.
	GameResetDay int `json:"game_reset_day"`
	// GameExpireAt is the game entitlement's own expiry: nil = it
	// follows the account expiry; when set, the earlier of the two
	// stops game service.
	GameExpireAt *time.Time `gorm:"index" json:"game_expire_at"`
	// GameLastResetAt is the last periodic game reset.
	GameLastResetAt *time.Time `json:"game_last_reset_at"`
	// GameToken fetches the game client config (batch 2/3); it is a
	// separate credential from SubToken so the two can leak and be
	// reset independently. A plain index, not unique: rows created
	// before the feature carry "" until a token is generated, and a
	// unique index would reject them all on migration.
	GameToken string `gorm:"size:64;index" json:"-"`
	// GameCredentialVersion versions the derived game credential
	// (design D3): resetting the game token or the main credentials
	// bumps it, which rotates the derived Hysteria2 password and
	// revokes every previously downloaded game config.
	GameCredentialVersion int64 `json:"game_credential_version"`
	// GameExhaustedAt is the panel-stamped moment the game quota ran
	// out (traffic capped or time used up), shared by every node so
	// they all judge exhaustion from the same instant; recovery
	// (renewal / reset / grant) clears it.
	GameExhaustedAt *time.Time `json:"game_exhausted_at"`
	// Remote-desktop entitlement (a copy of the plan's, or a direct
	// grant) — see RDEntitlement. The RD quota is a session count,
	// not a traffic pool: it never touches the account's traffic or
	// status.
	RDEntitlement
	// RDSource says who owns the entitlement above: "" = none,
	// "plan" = written by a plan application, "grant" = granted
	// directly by an admin.
	RDSource string `gorm:"size:8" json:"rd_source"`
	// RDExpireAt is the entitlement's own expiry: nil = it follows
	// the account expiry; when set, the earlier of the two stops
	// remote-desktop service (the GameExpireAt semantics).
	RDExpireAt *time.Time `gorm:"index" json:"rd_expire_at"`
	GroupIDs   []string   `gorm:"-" json:"groupIds"`
	NodeIDs    []string   `gorm:"-" json:"nodeIds"`    // direct node bindings
	InboundIDs []string   `gorm:"-" json:"inboundIds"` // direct inbound bindings
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// Used returns total used bytes.
func (u *User) Used() int64 { return u.UsedUp + u.UsedDown }

// ToModel converts to the core-facing user.
func (u *User) ToModel() model.User {
	return model.User{ID: u.ID, UUID: u.UUID, Password: u.Password, SSSeed: u.SSSeed}
}

// ShareSubscription is one shared copy of a user's subscription (design
// share-subscriptions D1): its own token, its own core credential set, its
// own traffic limit and expiry. Revoking a share deletes the row, which
// destroys the credentials with it. The main user's credentials stay the
// untouched "share zero". Credentials never leave the server in JSON; the
// portal renders the share link itself.
type ShareSubscription struct {
	ID           string     `gorm:"primaryKey;size:32" json:"id"`
	UserID       string     `gorm:"size:32;index" json:"userId"`
	Name         string     `gorm:"size:64" json:"name"`
	Token        string     `gorm:"size:64;uniqueIndex" json:"-"`
	Enabled      bool       `json:"enabled"`
	TrafficLimit int64      `json:"trafficLimit"` // bytes, 0 = unlimited (the main pool still caps, D3)
	UsedUp       int64      `json:"usedUp"`
	UsedDown     int64      `json:"usedDown"`
	ExpireAt     *time.Time `gorm:"index" json:"expireAt"`
	CredUUID     string     `gorm:"size:36" json:"-"`
	CredPassword string     `gorm:"size:64" json:"-"`
	CredSSSeed   string     `gorm:"size:64" json:"-"`
	LastUsedAt   *time.Time `json:"lastUsedAt"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
}

// Used returns the share's total used bytes.
func (sh *ShareSubscription) Used() int64 { return sh.UsedUp + sh.UsedDown }

// Capped reports whether the share's own traffic limit is exhausted.
func (sh *ShareSubscription) Capped() bool {
	return sh.TrafficLimit > 0 && sh.Used() >= sh.TrafficLimit
}

// Expired reports whether the share's own expiry has passed.
func (sh *ShareSubscription) Expired(now time.Time) bool {
	return sh.ExpireAt != nil && now.After(*sh.ExpireAt)
}

// Group grants inbounds to users.
type Group struct {
	ID        string `gorm:"primaryKey;size:32" json:"id"`
	Name      string `gorm:"size:64;uniqueIndex" json:"name"`
	Remark    string `gorm:"size:255" json:"remark"`
	IsDefault bool   `json:"isDefault"` // new users and inbounds join it unless told otherwise
	// Level opens every node whose Level is 1..Level to the group's users
	// (0 = no tier access); NodeIDs binds whole nodes regardless of level.
	Level int `json:"level"`
	// SpeedUpMbps / SpeedDownMbps are the group's plan: members without
	// their own limit get the highest plan among their groups (0 = none).
	SpeedUpMbps   int `json:"speedUpMbps"`
	SpeedDownMbps int `json:"speedDownMbps"`
	// A plan (Plan = true) is a group sold as a package. Applying it to a
	// user makes it the user's only plan group and sets the limits below;
	// the group's level, nodes, inbounds and speed decide what it reaches.
	Plan         bool   `gorm:"index" json:"plan"`
	TrafficLimit int64  `json:"trafficLimit"` // bytes, 0 = unlimited
	Days         int    `json:"days"`         // validity, 0 = no expiry
	ResetPolicy  string `gorm:"size:16" json:"resetPolicy"`
	ResetDay     int    `json:"resetDay"`
	DeviceLimit  int    `json:"deviceLimit"`
	IPLimit      int    `json:"ipLimit"`
	// NodeLimit caps how many own nodes a user on this plan may manage
	// (0 = no plan-level cap; the licence cap still applies).
	NodeLimit  int    `json:"nodeLimit"`
	Price      string `gorm:"size:32" json:"price"`      // shown only, e.g. "¥15 / 月"
	FallbackID string `gorm:"size:32" json:"fallbackId"` // plan applied on expiry; "" = the account expires
	Sort       int    `json:"sort"`
	// Sale lists the plan in the Telegram bot's shop at these prices (0 =
	// not sold that way).
	Sale       bool    `json:"sale"`
	PriceStars int     `json:"priceStars"` // Telegram Stars
	PriceCNY   float64 `json:"priceCny"`   // yuan, paid through EPay
	PriceUSDT  float64 `json:"priceUsdt"`  // USDT on TRON (TRC20)
	// NodeRates overrides node traffic multipliers for the plan's users
	// (professional edition), filled per request.
	NodeRates map[string]float64 `gorm:"-" json:"nodeRates,omitempty"`
	// NodeLimits caps each plan user's traffic on a node per period
	// (professional edition), filled per request.
	NodeLimits map[string]int64 `gorm:"-" json:"nodeLimits,omitempty"`
	// ViewGroups binds an ordered list of SubViewGroup ids whose
	// presentation pipeline runs over this plan's users' subscriptions.
	// Empty = subscriptions render exactly as before view groups existed.
	ViewGroups JSON[[]string] `json:"viewGroups"`
	ForwardEntitlement
	GameEntitlement
	RDEntitlement
	NodeIDs    []string  `gorm:"-" json:"nodeIds"`
	InboundIDs []string  `gorm:"-" json:"inboundIds"`
	UserCount  int64     `gorm:"-" json:"userCount"`
	CreatedAt  time.Time `json:"createdAt"`
}

// NodeNetBoot remembers accepted host boots even after the node moves to a
// new source. Retired boot IDs cannot be reused by a delayed heartbeat.
type NodeNetBoot struct {
	NodeID     string `gorm:"primaryKey;size:32"`
	BootID     string `gorm:"primaryKey;size:64"`
	LastUptime uint64
	Retired    bool
	UpdatedAt  time.Time
}

// NodeTrafficDaily is a node's NIC traffic per day (panel local time).
type NodeTrafficDaily struct {
	NodeID            string `gorm:"primaryKey;size:32" json:"nodeId"`
	Day               string `gorm:"primaryKey;size:10;index" json:"day"`
	Rx                int64  `json:"rx"`
	Tx                int64  `json:"tx"`
	AccountingVersion int    `json:"accountingVersion"` // 0 = legacy/unverified collection; 1 = identified samples
}

// NodeCost is what a node's server costs and when it renews. Cycle: month,
// quarter, halfyear, year or once.
type NodeCost struct {
	NodeID     string     `gorm:"primaryKey;size:32" json:"nodeId"`
	Provider   string     `gorm:"size:64" json:"provider"`
	Amount     float64    `json:"amount"`
	Currency   string     `gorm:"size:8" json:"currency"`
	Cycle      string     `gorm:"size:16" json:"cycle"`
	ExpireAt   *time.Time `json:"expireAt"`
	RenewalDay int        `json:"-"` // retain the billing day through shorter months
	Revision   uint64     `json:"revision"`
	AutoRenew  bool       `json:"autoRenew"`
	Note       string     `gorm:"size:255" json:"note"`
	WarnedFor  string     `gorm:"size:10" json:"-"` // expiry date the reminder was sent for
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// NodeProvider links a node to its hosting provider's API (BandwagonHost
// KiwiVM): the panel reads the plan and traffic, and with Sync calibrates
// the node's traffic cycle to the provider's figures.
type NodeProvider struct {
	NodeID    string     `gorm:"primaryKey;size:32" json:"nodeId"`
	Kind      string     `gorm:"size:16" json:"kind"` // bandwagon
	VEID      string     `gorm:"size:32" json:"veid"`
	APIKey    string     `gorm:"type:text" json:"-"` // sealed
	Sync      bool       `json:"sync"`
	Info      string     `gorm:"type:text" json:"-"` // last provider.Info (JSON)
	LastSync  *time.Time `json:"lastSync"`
	LastError string     `gorm:"size:255" json:"lastError"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// ProbeTarget is an address every node measures its latency to (TCP
// connect time), e.g. one China Telecom / Unicom / Mobile endpoint each.
type ProbeTarget struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	Name      string    `gorm:"size:64" json:"name"`
	Carrier   string    `gorm:"size:8" json:"carrier"` // ct / cu / cm / "" (other): the colour in charts
	Addr      string    `gorm:"size:255" json:"addr"`  // host:port
	SortOrder int       `json:"sortOrder"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"createdAt"`
}

// NodeLatency folds one node's probes of a target into a 5-minute slot.
type NodeLatency struct {
	NodeID   string    `gorm:"primaryKey;size:32" json:"-"`
	TargetID string    `gorm:"primaryKey;size:32" json:"target"`
	At       time.Time `gorm:"primaryKey;index" json:"t"`
	Sent     int       `json:"sent"`
	Lost     int       `json:"lost"`
	SumMs    float64   `json:"-"`
	MinMs    float64   `json:"min"`
	MaxMs    float64   `json:"max"`
	LastMs   float64   `json:"last"` // 0 when the last probe failed
	LastAt   time.Time `json:"lastAt"`
}

// GroupNode gives a group's users every inbound on a node.
type GroupNode struct {
	GroupID string `gorm:"primaryKey;size:32"`
	NodeID  string `gorm:"primaryKey;size:32;index"`
}

type GroupInbound struct {
	GroupID   string `gorm:"primaryKey;size:32"`
	InboundID string `gorm:"primaryKey;size:32;index"`
}

type UserGroup struct {
	UserID  string `gorm:"primaryKey;size:32"`
	GroupID string `gorm:"primaryKey;size:32;index"`
}

// UserAccess binds a user directly to a whole node (every inbound on it,
// including ones added later) or to one inbound, alongside group grants.
type UserAccess struct {
	UserID   string `gorm:"primaryKey;size:32"`
	Kind     string `gorm:"primaryKey;size:8"` // node / inbound
	TargetID string `gorm:"primaryKey;size:32;index"`
}

// GrantsSQL selects (user_id, inbound_id) for every way a user can be
// authorised on an inbound: group membership (its inbounds, its whole nodes,
// or nodes within its level), a direct inbound binding, or a node binding.
//
// Every branch also joins the inbound's node and applies the user-node
// isolation rule: an inbound on a user-owned node (nodes.owner_id set) is
// granted to its owner alone, and only once the node is approved — no grant
// path (group, level, direct binding, or a stale row written before the
// save-time checks existed) can hand it to anyone else or surface a
// pending/rejected node. Admin nodes (owner_id ” or NULL on rows that
// predate the column) are unaffected.
//
// The grant paths are independent: a group binding, a direct user
// binding and a level match (group level >= node level, branch five)
// each grant access on their own — none of them vetoes another. Node
// and group levels are COALESCE'd to 0 in the level branch: rows
// created before the level columns existed carry NULL, which must
// behave exactly like 0 (a bare comparison against NULL is never
// true and would silently disable the level path).
const GrantsSQL = `SELECT ug.user_id AS user_id, gi.inbound_id AS inbound_id FROM user_groups ug JOIN group_inbounds gi ON gi.group_id = ug.group_id JOIN inbounds i ON i.id = gi.inbound_id JOIN nodes n ON n.id = i.node_id WHERE (COALESCE(n.owner_id, '') = '' OR (n.owner_id = ug.user_id AND n.review_state = 'approved'))
UNION SELECT ua.user_id, ua.target_id FROM user_accesses ua JOIN inbounds i ON i.id = ua.target_id JOIN nodes n ON n.id = i.node_id WHERE ua.kind = 'inbound' AND (COALESCE(n.owner_id, '') = '' OR (n.owner_id = ua.user_id AND n.review_state = 'approved'))
UNION SELECT ua.user_id, i.id FROM user_accesses ua JOIN inbounds i ON i.node_id = ua.target_id JOIN nodes n ON n.id = i.node_id WHERE ua.kind = 'node' AND (COALESCE(n.owner_id, '') = '' OR (n.owner_id = ua.user_id AND n.review_state = 'approved'))
UNION SELECT ug.user_id, i.id FROM user_groups ug JOIN group_nodes gn ON gn.group_id = ug.group_id JOIN inbounds i ON i.node_id = gn.node_id JOIN nodes n ON n.id = i.node_id WHERE (COALESCE(n.owner_id, '') = '' OR (n.owner_id = ug.user_id AND n.review_state = 'approved'))
UNION SELECT ug.user_id, i.id FROM user_groups ug JOIN "groups" g ON g.id = ug.group_id JOIN nodes n ON COALESCE(n.level, 0) > 0 AND COALESCE(n.level, 0) <= COALESCE(g.level, 0) JOIN inbounds i ON i.node_id = n.id WHERE COALESCE(n.owner_id, '') = '' OR (n.owner_id = ug.user_id AND n.review_state = 'approved')`

// TrafficHourly keeps hourly traffic per user and node (90 days).
// InboundID attributes the row to one inbound on the node when the
// metering core is per-inbound (OpenVPN); "" is unattributed — every
// row written before the inbound dimension existed, and every other
// core's rows. It joined the primary key in schema migration 4, which
// rebuilt the key on existing databases (AutoMigrate never changes a
// primary key on its own).
type TrafficHourly struct {
	UserID    string    `gorm:"primaryKey;size:32"`
	NodeID    string    `gorm:"primaryKey;size:32"`
	Hour      time.Time `gorm:"primaryKey;index:idx_traffic_hourlies_hour"`
	InboundID string    `gorm:"primaryKey;size:32;not null;default:''"`
	Up        int64
	Down      int64
	// Older rows have no raw/account evidence. RecordedUp/Down track only
	// the portion captured after this schema, including mixed upgrade hours.
	RawRecorded  bool    `gorm:"not null;default:false"`
	RawUp        int64   `gorm:"not null;default:0"`
	RawDown      int64   `gorm:"not null;default:0"`
	RecordedUp   int64   `gorm:"not null;default:0"`
	RecordedDown int64   `gorm:"not null;default:0"`
	AccountUp    int64   `gorm:"not null;default:0"`
	AccountDown  int64   `gorm:"not null;default:0"`
	RateMin      float64 `gorm:"not null;default:0"`
	RateMax      float64 `gorm:"not null;default:0"`
}

// Certificate is a TLS certificate distributed to nodes.
type Certificate struct {
	ID        string     `gorm:"primaryKey;size:32" json:"id"`
	Domain    string     `gorm:"size:255;index" json:"domain"`
	Provider  string     `gorm:"size:32" json:"provider"` // acme / selfsigned / manual / cf-origin
	Challenge string     `gorm:"size:8" json:"challenge"` // acme: dns (Cloudflare) / http (node port 80)
	NodeID    string     `gorm:"size:32" json:"nodeId"`   // acme http: node that answers the challenge
	Cert      string     `gorm:"type:text" json:"cert"`
	Key       string     `gorm:"type:text" json:"-"` // sealed
	ExpireAt  *time.Time `json:"expireAt"`
	AutoRenew bool       `json:"autoRenew"`
	LastError string     `gorm:"size:2000" json:"lastError"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// ConfigRevision is one rendered NodeSpec; any revision can be rolled back to.
type ConfigRevision struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	NodeID    string    `gorm:"size:32;uniqueIndex:idx_rev_node" json:"nodeId"`
	Rev       int64     `gorm:"uniqueIndex:idx_rev_node" json:"rev"`
	Spec      string    `gorm:"type:text" json:"-"` // sealed JSON
	Reason    string    `gorm:"size:255" json:"reason"`
	Status    string    `gorm:"size:16" json:"status"` // pending / applied / failed
	Method    string    `gorm:"size:8" json:"method"`  // hot / reload
	Error     string    `gorm:"size:2000" json:"error"`
	CreatedAt time.Time `json:"createdAt"`
}

// Admin is a panel administrator.
type Admin struct {
	AvatarEmail    string         `gorm:"size:254" json:"-"` // display preference, not a verified login/recovery address
	Role           string         `gorm:"size:16" json:"role"`
	NodeIDs        JSON[[]string] `json:"nodeIds"`
	ID             string         `gorm:"primaryKey;size:32" json:"id"`
	Username       string         `gorm:"size:64;uniqueIndex" json:"username"`
	PasswordHash   string         `gorm:"size:100" json:"-"`
	TOTPSecret     string         `gorm:"size:255" json:"-"` // sealed
	TOTPEnabled    bool           `json:"totpEnabled"`
	TOTPPending    string         `gorm:"size:255" json:"-"` // sealed; becomes TOTPSecret once a code verifies
	TokenVersion   int            `json:"-"`                 // bumped to revoke every issued session
	FailedAttempts int            `json:"-"`
	LockedUntil    *time.Time     `json:"-"`
	LastLoginAt    *time.Time     `json:"lastLoginAt"`
	GitHubID       int64          `gorm:"index" json:"-"`             // bound GitHub account (sign-in)
	GitHubLogin    string         `gorm:"size:64" json:"githubLogin"` // its username, for display
	// RecoveryCodes are SHA-256 hashes of one-time codes that stand in for
	// a TOTP code when the authenticator is lost; each works once.
	RecoveryCodes JSON[[]string] `json:"-"`
	CreatedAt     time.Time      `json:"createdAt"`
}

// PortalSessionEpoch serializes user-center session revocation and renewal.
// It is runtime authentication state and is not restored from backups.
type PortalSessionEpoch struct {
	UserID  string `gorm:"primaryKey;size:32"`
	Version uint64 `gorm:"not null;default:1"`
}

func (PortalSessionEpoch) TableName() string { return "portal_session_epochs" }

// PortalSession is one revocable user-center browser, never an admin session.
type PortalSession struct {
	Epoch      uint64    `gorm:"not null;default:1" json:"-"`
	ID         string    `gorm:"primaryKey;size:32" json:"id"`
	UserID     string    `gorm:"size:32;index" json:"-"`
	Via        string    `gorm:"size:16" json:"via"`
	SubFP      string    `gorm:"size:16" json:"-"`
	IdentityFP string    `gorm:"size:80" json:"-"`
	IP         string    `gorm:"size:64" json:"ip"`
	UserAgent  string    `gorm:"size:255" json:"-"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeen   time.Time `json:"lastSeen"`
	ExpiresAt  time.Time `gorm:"index" json:"expiresAt"`
	Revoked    bool      `json:"-"`
}

// AdminSession is one signed-in browser (the JWT carries its id): listed in
// the settings, revocable one by one. Sudo marks a recent re-verification
// that unlocks sensitive actions for a few minutes.
type AdminSession struct {
	PasskeyID string     `gorm:"size:32;index" json:"-"`
	ID        string     `gorm:"primaryKey;size:32" json:"id"`
	AdminID   string     `gorm:"size:40;index" json:"-"` // admin id, or "tg:" + Telegram admin id
	Username  string     `gorm:"size:64" json:"username"`
	Via       string     `gorm:"size:16" json:"via"` // password / github / telegram
	IP        string     `gorm:"size:64;index" json:"ip"`
	UserAgent string     `gorm:"size:255" json:"userAgent"`
	CreatedAt time.Time  `json:"createdAt"`
	LastSeen  time.Time  `json:"lastSeen"`
	ExpiresAt time.Time  `json:"expiresAt"`
	SudoUntil *time.Time `json:"-"`
	Revoked   bool       `json:"revoked"`
}

// SSOProvider is a single sign-on provider for the admin login page: an
// OpenID Connect issuer (endpoints discovered) or a plain OAuth 2.0 server.
type SSOProvider struct {
	ID           string    `gorm:"primaryKey;size:32" json:"id"`
	Name         string    `gorm:"size:64" json:"name"` // button label
	Kind         string    `gorm:"size:16" json:"kind"` // oidc / oauth2
	Issuer       string    `gorm:"size:255" json:"issuer"`
	AuthURL      string    `gorm:"size:255" json:"authUrl"`
	TokenURL     string    `gorm:"size:255" json:"tokenUrl"`
	UserInfoURL  string    `gorm:"size:255" json:"userInfoUrl"`
	ClientID     string    `gorm:"size:255" json:"clientId"`
	ClientSecret string    `gorm:"size:512" json:"-"` // sealed
	Scopes       string    `gorm:"size:255" json:"scopes"`
	SubjectField string    `gorm:"size:64" json:"subjectField"` // userinfo field identifying the account
	LoginField   string    `gorm:"size:64" json:"loginField"`   // userinfo field shown as the account name
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"createdAt"`
}

// SSOBinding ties an external account to a panel admin.
type SSOBinding struct {
	ProviderID string    `gorm:"primaryKey;size:32" json:"providerId"`
	Subject    string    `gorm:"primaryKey;size:255" json:"-"`
	AdminID    string    `gorm:"size:32;index" json:"-"`
	Login      string    `gorm:"size:255" json:"login"`
	CreatedAt  time.Time `json:"createdAt"`
}

// InboundHealth is the latest reachability probe of an inbound from the
// panel (TCP connect, plus a TLS handshake for TLS / REALITY).
type InboundHealth struct {
	InboundID string    `gorm:"primaryKey;size:32" json:"-"`
	OK        bool      `json:"ok"`
	LatencyMs int       `json:"latencyMs"`
	Error     string    `gorm:"size:255" json:"error"`
	Fails     int       `json:"fails"` // consecutive failures
	Alerted   bool      `json:"-"`
	Since     time.Time `json:"since"` // when the current state began
	CheckedAt time.Time `json:"checkedAt"`
}

// LoginBan tracks failed sign-ins per client IP; past the threshold the IP
// is banned, for longer each time it happens again.
type LoginBan struct {
	IP        string     `gorm:"primaryKey;size:64" json:"ip"`
	Failures  int        `json:"failures"` // in the current window
	WindowAt  time.Time  `json:"-"`
	Bans      int        `json:"bans"` // times banned so far
	Until     *time.Time `json:"until"`
	Reason    string     `gorm:"size:255" json:"reason"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// AuditLog records every write operation.
type AuditLog struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Admin     string    `gorm:"size:64;index" json:"admin"`
	Action    string    `gorm:"size:64;index" json:"action"`
	Target    string    `gorm:"size:255" json:"target"`
	Detail    string    `gorm:"type:text" json:"detail"`
	IP        string    `gorm:"size:64" json:"ip"`
	CreatedAt time.Time `gorm:"index" json:"createdAt"`
}

// Endpoint is one way for clients to reach an inbound (direct / cdn / relay).
type Endpoint struct {
	ID           string    `gorm:"primaryKey;size:32" json:"id"`
	ShareName    string    `gorm:"size:64" json:"shareName,omitempty"` // explicit managed-relay subscription name
	InboundID    string    `gorm:"size:32;index" json:"inboundId"`
	Kind         string    `gorm:"size:16;index:idx_endpoints_cdn_profile_kind,priority:2" json:"kind"` // direct / cdn / relay
	Address      string    `gorm:"size:255" json:"address"`
	Port         int       `json:"port"`
	SNI          string    `gorm:"size:255" json:"sni"`
	Host         string    `gorm:"size:255" json:"host"`
	Path         string    `gorm:"size:255" json:"path"`
	CDNProfileID string    `gorm:"size:32;index:idx_endpoints_cdn_profile_kind,priority:1" json:"cdnProfileId"`
	RelayChainID string    `gorm:"size:32;index" json:"relayChainId"`
	Remark       string    `gorm:"size:255" json:"remark"`
	SortOrder    int       `json:"sortOrder"`
	CreatedAt    time.Time `json:"createdAt"`
}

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

// Outbound is a node egress (persisted model.Outbound).
type Outbound struct {
	ID               string             `gorm:"primaryKey;size:32" json:"id"`
	NodeID           string             `gorm:"size:32;index;uniqueIndex:idx_out_node_tag" json:"nodeId"`
	Tag              string             `gorm:"size:64;uniqueIndex:idx_out_node_tag" json:"tag"`
	Type             model.OutboundType `gorm:"size:16" json:"type"`
	Settings         json.RawMessage    `gorm:"type:text;serializer:rawjson" json:"settings,omitempty"`
	SourceNodeID     string             `gorm:"size:32;index" json:"sourceNodeId,omitempty"`
	NodeRefInboundID string             `gorm:"size:32;index" json:"nodeRefInboundId"`
	Detour           string             `gorm:"size:64" json:"detour"`
	ChainID          string             `gorm:"size:32;index" json:"chainId"` // managed by a chain
	ServiceUserID    string             `gorm:"size:32" json:"serviceUserId"` // node_ref credentials
	Remark           string             `gorm:"size:255" json:"remark"`
	CreatedAt        time.Time          `json:"createdAt"`
	UpdatedAt        time.Time          `json:"updatedAt"`
}

// ChainHop is one node in a relay chain. The last hop is the landing inbound.
type ChainHop struct {
	NodeID     string `json:"nodeId"`
	InboundID  string `json:"inboundId,omitempty"`  // proxy mode: relay inbound; last hop: landing inbound
	Port       int    `json:"port,omitempty"`       // l4 mode: listen port on the relay
	TunnelPort int    `json:"tunnelPort,omitempty"` // managed tunnel receiver on this hop
}

// ForwardRemote is one target of a standalone forward rule.
type ForwardRemote struct {
	Addr    string `json:"addr"` // host:port
	Weight  int    `json:"weight,omitempty"`
	Enabled bool   `json:"enabled"`
}

// ForwardEntitlement is what a plan grants for self-service forwarding;
// FwdMax 0 = none. Users hold a copy, applied with the plan.
type ForwardEntitlement struct {
	FwdMax       int     `json:"fwdMax"`    // rules
	FwdPortLo    int     `json:"fwdPortLo"` // listen port range (0 = 10000–60000)
	FwdPortHi    int     `json:"fwdPortHi"`
	FwdTraffic   int64   `json:"fwdTraffic"`   // bytes per period, 0 = unlimited
	FwdRate      float64 `json:"fwdRate"`      // multiplier on top of the node's (0 = 1)
	FwdSpeedMbps int     `json:"fwdSpeedMbps"` // per rule, each direction; 0 = unlimited
}

// ForwardRule is a standalone L4 port forward on a node (realm).
type ForwardRule struct {
	ID         string                `gorm:"primaryKey;size:32" json:"id"`
	NodeID     string                `gorm:"size:32;index" json:"nodeId"`
	UserID     string                `gorm:"size:32;index" json:"userId,omitempty"` // owner of a self-service rule ("" = admin's)
	Engine     string                `gorm:"size:8" json:"engine"`                  // "" realm / gost
	Name       string                `gorm:"size:64" json:"name"`
	ListenIP   string                `gorm:"size:64" json:"listenIp"`
	ListenPort int                   `json:"listenPort"`
	Network    string                `gorm:"size:16" json:"network"` // tcp / udp / tcp,udp
	Remotes    JSON[[]ForwardRemote] `json:"remotes"`
	Balance    string                `gorm:"size:16" json:"balance"` // "" (first only, extras as fallback list) / roundrobin / iphash
	Failover   bool                  `json:"failover"`               // drop unreachable remotes (probed from the node)
	Through    string                `gorm:"size:64" json:"through"`
	// Tunnel between a relay realm (role client) and a landing realm (role
	// server): ws / tls / wss with Host / Path / SNI.
	TunnelRole  string                `gorm:"size:8" json:"tunnelRole"` // "" / client / server
	TunnelType  string                `gorm:"size:8" json:"tunnelType"` // ws / tls / wss
	TunnelHost  string                `gorm:"size:255" json:"tunnelHost"`
	TunnelPath  string                `gorm:"size:255" json:"tunnelPath"`
	TunnelSNI   string                `gorm:"size:255" json:"tunnelSni"`
	TunnelAuth  string                `gorm:"size:128" json:"tunnelAuth"` // gost relay password
	RateIn      int                   `json:"rateIn"`                     // gost: KB/s, 0 = unlimited
	RateOut     int                   `json:"rateOut"`
	MaxConns    int                   `json:"maxConns"` // gost: concurrent connections
	SendProxy   int                   `json:"sendProxy"`
	AcceptProxy bool                  `json:"acceptProxy"`
	Enabled     bool                  `json:"enabled"`
	Health      JSON[map[string]bool] `json:"health"` // remote -> down (failover)
	Remark      string                `gorm:"size:255" json:"remark"`
	CreatedAt   time.Time             `json:"createdAt"`
	UpdatedAt   time.Time             `json:"updatedAt"`
}

// HopProbe is the latest latency measurement of one hop.
type HopProbe struct {
	NodeID    string `json:"nodeId"`
	LatencyMs int    `json:"latencyMs"`
	OK        bool   `json:"ok"`
	Skipped   bool   `json:"skipped,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Chain is an ingress relay path to a landing inbound.
type Chain struct {
	BatchID       string                 `gorm:"size:32;index" json:"batchId,omitempty"` // multi-entry creation group
	Managed       bool                   `gorm:"default:false" json:"managed"`
	Disabled      bool                   `gorm:"default:false" json:"disabled"`
	TunnelType    string                 `gorm:"size:16" json:"tunnelType,omitempty"`
	TunnelAuth    string                 `gorm:"type:text" json:"-"` // sealed, managed tunnel only
	TargetRevs    JSON[map[string]int64] `json:"targetRevs,omitempty"`
	ID            string                 `gorm:"primaryKey;size:32" json:"id"`
	Name          string                 `gorm:"size:64;uniqueIndex" json:"name"`
	Mode          string                 `gorm:"size:8" json:"mode"` // l4 / proxy
	Hops          JSON[[]ChainHop]       `json:"hops"`
	ServiceUserID string                 `gorm:"size:32" json:"serviceUserId"`
	Probe         JSON[[]HopProbe]       `json:"probe"`
	ProbedAt      *time.Time             `json:"probedAt"`
	Remark        string                 `gorm:"size:255" json:"remark"`
	CreatedAt     time.Time              `json:"createdAt"`
	UpdatedAt     time.Time              `json:"updatedAt"`
}

// RoutingRule is a persisted model.RouteRule.
type RoutingRule struct {
	ID          string                 `gorm:"primaryKey;size:32" json:"id"`
	NodeID      string                 `gorm:"size:32;index" json:"nodeId"`
	Match       JSON[model.RouteMatch] `json:"match"`
	OutboundTag string                 `gorm:"size:64" json:"outboundTag"`
	Priority    int                    `json:"priority"`
	ChainID     string                 `gorm:"size:32;index" json:"chainId"` // managed by a chain
	Remark      string                 `gorm:"size:255" json:"remark"`
	CreatedAt   time.Time              `json:"createdAt"`
}

// InboundTemplate generates inbounds on many nodes.
type InboundTemplate struct {
	ID          string               `gorm:"primaryKey;size:32" json:"id"`
	Name        string               `gorm:"size:64;uniqueIndex" json:"name"`
	Builtin     bool                 `json:"builtin"`
	Description string               `gorm:"size:255" json:"description"`
	Items       JSON[[]TemplateItem] `json:"items"`
	Groups      JSON[[]string]       `json:"groups"`
	BoundLabels JSON[[]string]       `json:"boundLabels"`
	CreatedAt   time.Time            `json:"createdAt"`
	UpdatedAt   time.Time            `json:"updatedAt"`
}

// TemplateRun holds an immutable preview and its per-node application result.
// Snapshot contains generated credentials and is encrypted by the panel.
type TemplateRun struct {
	ID         string          `gorm:"primaryKey;size:32" json:"id"`
	TemplateID string          `gorm:"size:32;index" json:"templateId"`
	State      string          `gorm:"size:16;index" json:"state"`
	Snapshot   string          `json:"-"`
	Results    json.RawMessage `gorm:"type:text;serializer:rawjson" json:"-"`
	ExpiresAt  time.Time       `gorm:"index" json:"expiresAt"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

// TemplateItem describes one inbound a template generates.
type TemplateItem struct {
	OutboundIPStrategy model.OutboundIPStrategy `json:"outboundIPStrategy,omitempty"`
	Key                string                   `json:"key"` // stable id within the template
	Name               string                   `json:"name,omitempty"`
	Core               model.CoreType           `json:"core"` // concrete core or auto
	Protocol           model.ProtocolSpec       `json:"protocol"`
	Transport          model.TransportSpec      `json:"transport"`
	Security           model.SecuritySpec       `json:"security"`
	Sniffing           model.SniffSpec          `json:"sniffing"`
	Port               PortPolicy               `json:"port"`
	TagPattern         string                   `json:"tagPattern"` // e.g. "{node.name}-{protocol}"
	Cert               string                   `json:"cert"`       // acme / wildcard:<certId> / selfsigned / none
	Endpoints          []EndpointTemplate       `json:"endpoints"`
}

// PortPolicy picks ports per node.
type PortPolicy struct {
	Mode  string `json:"mode"` // fixed / range
	Fixed int    `json:"fixed,omitempty"`
	Min   int    `json:"min,omitempty"`
	Max   int    `json:"max,omitempty"`
}

// EndpointTemplate generates endpoints for each generated inbound.
type EndpointTemplate struct {
	Kind         string `json:"kind"` // direct / cdn / relay
	CDNProfileID string `json:"cdnProfileId,omitempty"`
	RelayChainID string `json:"relayChainId,omitempty"`
	Address      string `json:"address,omitempty"` // may use variables
	Port         int    `json:"port,omitempty"`
}

// Setting is a key/value system setting.
type Setting struct {
	Key   string `gorm:"primaryKey;size:64" json:"key"`
	Value string `gorm:"type:text" json:"value"`
}

// NotificationState coordinates operational notice attempts across instances.
// Message bodies and credentials are never persisted here.
type NotificationState struct {
	Key         string `gorm:"primaryKey;size:64"`
	NodeID      string `gorm:"size:32;index"`
	Fingerprint string `gorm:"size:64"`
	Token       string `gorm:"size:32"`
	Open        bool
	LastAttempt *time.Time
	Suppressed  int64
	UpdatedAt   time.Time `gorm:"index"`
}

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

// TGAdmin is a Telegram chat allowed to administer the panel. Owners see
// everything; operators only the nodes they are bound to.
// AIKnowledgeDocument is an owner-managed document used by the AI assistant.
// Audience controls whether a portal conversation may retrieve it.
type AIKnowledgeDocument struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	Title     string    `gorm:"size:160" json:"title"`
	Body      string    `gorm:"type:text" json:"body"`
	Audience  string    `gorm:"size:16;index" json:"audience"` // portal / admin
	Enabled   bool      `json:"enabled"`
	Revision  int       `json:"revision"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type TGAdmin struct {
	AvatarEmail string         `gorm:"size:254" json:"-"` // avatar preference only
	ID          string         `gorm:"primaryKey;size:32" json:"id"`
	ChatID      int64          `gorm:"uniqueIndex" json:"chatId"`
	Name        string         `gorm:"size:64" json:"name"`
	Role        string         `gorm:"size:16" json:"role"` // owner / operator
	NodeIDs     JSON[[]string] `json:"nodeIds"`
	Notify      bool           `json:"notify"`
	CreatedAt   time.Time      `json:"createdAt"`
}

// AllModels lists every table for migration.
func AllModels() []any {
	return []any{
		&Website{}, &RestoreDrill{}, &Node{}, &Core{}, &Inbound{}, &MuxGroup{}, &User{}, &Group{}, &GroupInbound{}, &UserGroup{}, &UserAccess{},
		&TrafficHourly{}, &Certificate{}, &ConfigRevision{}, &Admin{}, &Passkey{}, &UserPasskey{}, &AccountRecoveryCode{}, &AuditLog{},
		&Endpoint{}, &CDNProfile{}, &Outbound{}, &Chain{}, &RoutingRule{}, &InboundTemplate{}, &TemplateRun{},
		&SubProcessingGroup{}, &SubProcessingGroupVersion{}, &SubViewGroup{}, &Setting{}, &AIKnowledgeDocument{}, &SubTemplate{}, &DNSProvider{}, &DomainBinding{}, &SubSource{}, &SubSourceNode{}, &SubSourceRefresh{}, &SubProfile{}, &TGAdmin{},
		&UserDevice{}, &TagTraffic{}, &ForwardRule{}, &UserNodeQuota{}, &ShareSubscription{},
		&UserIPSighting{}, &SubFetchStat{}, &UserDestStat{},
		&TrafficDaily{}, &TagTrafficDaily{}, &NodeMetric{}, &NodeResourceAlert{}, &AdminSession{}, &PortalSession{}, &PortalSessionEpoch{}, &LoginBan{}, &InboundHealth{}, &SSOProvider{}, &SSOBinding{}, &UserSSOBinding{}, &GroupNode{}, &NodeTrafficDaily{}, &NodeNetBoot{}, &NodeCost{},
		&DNSConfig{}, &RuleSet{}, &APIToken{}, &IdempotencyKey{}, &Webhook{}, &WebhookDelivery{}, &Plugin{},
		&Order{}, &RedeemCode{}, &TrafficPack{}, &PlanNodeRate{}, &PlanNodeLimit{}, &UserNotice{},
		&ClusterOperation{}, &ClusterDelivery{}, &OperationalStatus{}, &NotificationState{}, &RelayBusinessStatus{}, &PaymentReceipt{}, &ShopBuyerLock{}, &RefundJob{}, &USDTReservation{}, &TrafficInbox{}, &TrafficCursor{}, &TrafficBatchSeen{}, &ClusterLease{}, &ClusterSecret{}, &AgentPresence{}, &BusPayload{}, &EphemeralKV{}, &ClusterMember{}, &Coupon{}, &CouponUse{}, &Ticket{}, &TicketMessage{}, &NodeProvider{}, &ProbeTarget{}, &NodeLatency{}, &NodeRouteTrace{}, &NodeRouteLine{}, &NodeRouteSchedule{}, &NodeRouteScheduleState{}, &NodeMediaCheck{}, &NodeUnlock{}, &UnlockClient{}, &UnlockTrafficDay{}, &NodeGame{}, &GameTrafficDay{}, &GameSession{}, &UpgradeRollout{}, &NodeExternalMetric{}, &CDNIPReport{}, &NodeLineAccess{},
		&RemotePanel{}, &HAJoinToken{}, &HAPeer{}, &VPNCa{}, &UserOVPNCert{}, &OVPNProfileToken{}, &OVPNServerCert{}, &OVPNStaticIP{}, &OVPNCertAlert{}, &OVPNEvent{}, &UserWGKey{}, &WGStaticIP{}, &WGProfileToken{}, &WGRegCode{}, &WGDeviceToken{}, &WGPeerPSK{}, &RDDevice{}, &RDSession{}, &RDFileTransfer{}, &ClientRelease{},
	}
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

// TrafficDaily is a user's traffic on a node per day (panel local time). It
// outlives the hourly rows, which expire after 90 days.
type TrafficDaily struct {
	UserID string `gorm:"primaryKey;size:32"`
	NodeID string `gorm:"primaryKey;size:32"`
	Day    string `gorm:"primaryKey;size:10;index"` // YYYY-MM-DD
	// InboundID: see TrafficHourly — "" is unattributed (pre-dimension
	// history and non-per-inbound cores).
	InboundID string `gorm:"primaryKey;size:32;not null;default:''"`
	Up        int64
	Down      int64
}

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

// TrafficInbox holds traffic the panel has acknowledged to an agent but
// not yet settled into users and statistics. It is written in the same
// transaction as the batch markers below, so an acknowledged batch is never
// lost or counted twice. UserID may also be a tag counter ("inbound>>>tag").
type TrafficInbox struct {
	NodeID string `gorm:"primaryKey;size:32"`
	UserID string `gorm:"primaryKey;size:200"`
	// InboundID carries a delta's inbound attribution (see
	// TrafficHourly) through settlement; "" is unattributed.
	InboundID string `gorm:"primaryKey;size:32;not null;default:''"`
	Up        int64  `gorm:"not null;default:0"`
	Down      int64  `gorm:"not null;default:0"`
}

// TrafficCursor is the highest batch sequence number accepted from an
// agent's traffic queue (Epoch names the queue).
type TrafficCursor struct {
	NodeID    string `gorm:"primaryKey;size:32"`
	Epoch     string `gorm:"primaryKey;size:64"`
	LastSeq   int64  `gorm:"not null;default:0"`
	UpdatedAt time.Time
}

// TrafficBatchSeen remembers batch IDs from agents that send no sequence
// numbers, for 30 days.
type TrafficBatchSeen struct {
	NodeID    string    `gorm:"primaryKey;size:32"`
	BatchID   string    `gorm:"primaryKey;size:64"`
	CreatedAt time.Time `gorm:"index"`
}

// TagTrafficDaily is an inbound's or outbound's traffic per day (raw bytes).
type TagTrafficDaily struct {
	NodeID string `gorm:"primaryKey;size:32"`
	Kind   string `gorm:"primaryKey;size:16"`
	Tag    string `gorm:"primaryKey;size:128"`
	Day    string `gorm:"primaryKey;size:10;index"`
	Up     int64
	Down   int64
}

// NodeMetric is a node's resource usage averaged over a 5-minute slot.
type NodeMetric struct {
	NodeID string    `gorm:"primaryKey;size:32" json:"-"`
	At     time.Time `gorm:"primaryKey" json:"t"`
	CPU    float64   `json:"cpu"`
	Mem    float64   `json:"mem"`
	Disk   float64   `json:"disk"`
	RxBps  uint64    `json:"rx"`
	TxBps  uint64    `json:"tx"`
	Load1  float64   `json:"load"`
	Load5  float64   `json:"load5"`
	Load15 float64   `json:"load15"`
	Swap   float64   `json:"swap"`
	N      int       `json:"-"` // samples averaged so far
}

// NodeResourceAlert is the persisted breach state of one (node, metric)
// resource threshold rule. Keeping it in the database means a leader
// change neither replays an alert that already went out nor loses the
// recovery notice for a breach the old leader reported.
type NodeResourceAlert struct {
	NodeID    string    `gorm:"primaryKey;size:32"`
	Metric    string    `gorm:"primaryKey;size:16"` // cpu / mem / disk
	Active    bool      // a breach alert is outstanding
	Since     time.Time // first slot of the current breach
	LastValue float64   // latest slot value seen for the metric
	UpdatedAt time.Time
}

// NodeExternalMetric is the latest value of a custom metric an outside
// service (a monitoring plugin) reports for a node, such as a latency seen
// from somewhere. It is shown as reported, labelled with its source, and
// never feeds node status, heartbeats or billing.
type NodeExternalMetric struct {
	NodeID      string    `gorm:"primaryKey;size:32" json:"nodeId"`
	Source      string    `gorm:"primaryKey;size:64" json:"source"` // plugin id, or "token:<id>" / "admin"
	SourceLabel string    `gorm:"size:64" json:"sourceLabel,omitempty"`
	Name        string    `gorm:"primaryKey;size:40" json:"name"`
	Label       string    `gorm:"size:40" json:"label,omitempty"`
	Unit        string    `gorm:"size:8" json:"unit"`
	Value       float64   `json:"value"`
	At          time.Time `gorm:"index" json:"at"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// UserNodeQuota is a user's traffic on one node beyond the account quota:
// a node-only traffic pack (used before the account quota, one-off: it does
// not refill on a traffic reset) and a per-period cap on the node. Bytes are
// counted after the node's multiplier.
type UserNodeQuota struct {
	UserID    string `gorm:"primaryKey;size:32" json:"userId"`
	NodeID    string `gorm:"primaryKey;size:32;index" json:"nodeId"`
	Extra     int64  `json:"extra"`     // traffic pack size
	ExtraUsed int64  `json:"extraUsed"` // drawn from the pack so far
	Limit     int64  `json:"limit"`     // cap on this node per period, 0 = none
	Used      int64  `json:"used"`      // traffic on this node this period
	// Source says who owns Limit: "" / "manual" = an admin set it in the
	// user drawer, "plan" = materialised from the user's plan. The pack
	// (Extra) is always the admin's, whatever the source.
	Source    string    `gorm:"size:8" json:"source"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// PackLeft is what remains of the traffic pack.
func (q UserNodeQuota) PackLeft() int64 { return max(q.Extra-q.ExtraUsed, 0) }

// Capped reports whether the per-node cap is reached.
func (q UserNodeQuota) Capped() bool { return q.Limit > 0 && q.Used >= q.Limit }

// OnlineDevice is one source IP a user is connected from, with the nodes it
// reached and, when the same IP fetched the subscription, the client's model.
type OnlineDevice struct {
	IP       string    `json:"ip"`
	Nodes    []string  `json:"nodes"`
	Seen     time.Time `json:"seen"`
	Model    string    `json:"model,omitempty"`
	OS       string    `json:"os,omitempty"`
	Excluded string    `json:"excluded,omitempty"` // trusted, cdn, or node; not counted toward IPLimit
	// Geo comes from the route city database when one is enabled, and
	// GeoState says why it is empty otherwise. Network is the carrier or
	// organisation, from the same row or the ASN database.
	Geo      string `json:"geo,omitempty"`
	Network  string `json:"network,omitempty"`
	GeoState string `json:"geoState,omitempty"`
	// RelayNodes identifies upstream nodes whose known address matches IP.
	// An address match is evidence of a hop, never proof of a client's identity.
	RelayNodes []OnlineNodeRef `json:"relayNodes,omitempty"`
}

// OnlineNodeRef retains stable IDs alongside display names (names may change).
type OnlineNodeRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// OnlineNode is a node that currently reports this user's connections.
// Relay paths describe configured topology, not proof that a particular flow
// traversed every configured node.
type OnlineNode struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Seen         time.Time       `json:"seen"`
	RelayTargets []OnlineNodeRef `json:"relayTargets,omitempty"`
}

// UserDevice is a client device (HWID) that fetched a user's subscription.
// UserIPSighting is one (user, source IP) pair the fleet has seen online:
// the raw material for IP-churn abuse detection (many distinct IPs in a
// day = the account is being shared in rotation, which the simultaneous
// ip_limit cannot see). Rows are pruned after a week.
type UserIPSighting struct {
	UserID    string    `gorm:"primaryKey;size:32" json:"userId"`
	IP        string    `gorm:"primaryKey;size:64" json:"ip"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `gorm:"index" json:"lastSeen"`
}

// SubFetchStat aggregates subscription fetches per user, hour, source IP
// and client UA: the raw material for leak detection (one subscription
// pulled from many IPs / by many different clients in a day). Rows are
// pruned after a week.
type SubFetchStat struct {
	UserID string    `gorm:"primaryKey;size:32" json:"userId"`
	Hour   time.Time `gorm:"primaryKey" json:"hour"`
	IP     string    `gorm:"primaryKey;size:64" json:"ip"`
	UA     string    `gorm:"primaryKey;size:255" json:"ua"`
	Count  int       `json:"count"`
}

// UserDestStat is one user's destination-shape aggregate for one hour on
// one node, reported by the agent (counts only — raw destinations never
// leave the node): the raw material for P2P-shape detection. DstIPs is a
// lower bound when Saturated (the agent's dedup set overflowed). Rows
// are pruned after a week.
type UserDestStat struct {
	UserID         string    `gorm:"primaryKey;size:32" json:"userId"`
	Hour           time.Time `gorm:"primaryKey" json:"hour"`
	NodeID         string    `gorm:"primaryKey;size:32" json:"nodeId"`
	DstIPs         int       `json:"dstIps"`
	Connections    int       `json:"connections"`
	UDPConnections int       `json:"udpConnections"`
	Saturated      bool      `json:"saturated"`
	// Approx: the bucket's user attribution is approximate (sing-box
	// source-IP ownership, design batch 2); alerts say so.
	Approx bool `json:"approx"`
}

type UserDevice struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	UserID    string    `gorm:"size:32;uniqueIndex:idx_user_hwid" json:"userId"`
	HWID      string    `gorm:"column:hwid;size:128;uniqueIndex:idx_user_hwid" json:"hwid"`
	OS        string    `gorm:"size:64" json:"os"`
	Model     string    `gorm:"size:128" json:"model"`
	UserAgent string    `gorm:"size:255" json:"userAgent"`
	IP        string    `gorm:"size:64" json:"ip"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
	// SubLastSeen / GameLastSeen stamp the most recent fetch in each
	// scope: the ordinary subscription and the game config (design
	// game-acceleration D7). One row serves both scopes — the unique
	// (user, hwid) index forbids a row per scope — but the device
	// limits count per scope: a row is a subscription device when
	// SubLastSeen is set, a game device when GameLastSeen is set.
	// Rows predating scoped counting have neither stamp and count as
	// subscription devices, which is all they ever fetched.
	SubLastSeen  *time.Time `json:"subLastSeen"`
	GameLastSeen *time.Time `json:"gameLastSeen"`
}

// TagTraffic accumulates the bytes an inbound or outbound of a node carried
// since its last reset (Kind "inbound" / "outbound").
type TagTraffic struct {
	NodeID    string    `gorm:"size:32;uniqueIndex:idx_tag_traffic" json:"nodeId"`
	Kind      string    `gorm:"size:16;uniqueIndex:idx_tag_traffic" json:"kind"`
	Tag       string    `gorm:"size:128;uniqueIndex:idx_tag_traffic" json:"tag"`
	Up        int64     `json:"up"`
	Down      int64     `json:"down"`
	UpdatedAt time.Time `json:"updatedAt"`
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

// Order is a plan bought in the Telegram bot. Its ID is what the payment
// provider echoes back (invoice payload, out_trade_no). PayRef holds the
// provider's transaction id: unique, so one payment fulfils one order.
type Order struct {
	ID           string     `gorm:"primaryKey;size:32" json:"id"`
	TelegramID   int64      `gorm:"index" json:"telegramId"`
	TGName       string     `gorm:"size:64" json:"tgName"`
	UserID       string     `gorm:"size:32;index" json:"userId"`
	PlanID       string     `gorm:"size:32" json:"planId"`
	PlanName     string     `gorm:"size:64" json:"planName"`
	Kind         string     `gorm:"size:8" json:"kind"` // "" = plan, pack = traffic pack
	PackID       string     `gorm:"size:32" json:"packId"`
	Method       string     `gorm:"size:16;index" json:"method"` // stars / epay / usdt / code / manual
	Amount       string     `gorm:"size:32" json:"amount"`       // decimal text in Currency
	Currency     string     `gorm:"size:8" json:"currency"`      // XTR / CNY / USDT
	Status       string     `gorm:"size:16;index" json:"status"` // pending / processing / paid / expired / cancelled / failed / refund_pending / refunded
	PayRef       *string    `gorm:"size:128;uniqueIndex" json:"payRef"`
	Detail       string     `gorm:"size:255" json:"detail"`
	CreatedAt    time.Time  `gorm:"index" json:"createdAt"`
	ExpiresAt    time.Time  `json:"expiresAt"`
	PaidAt       *time.Time `json:"paidAt"`
	Entitlements string     `gorm:"type:text" json:"-"`     // versioned purchase-time limits; empty on legacy orders
	PayAddress   string     `gorm:"size:128" json:"-"`      // frozen USDT receiving address
	StarsURL     string     `gorm:"type:text" json:"-"`     // cached native checkout link; never expose in admin responses
	StarsBotID   int64      `json:"-"`                      // links belong to the bot that created them
	Chain        string     `gorm:"size:16" json:"chain"`   // USDT network (tron, bsc, polygon, arbitrum; "" = tron)
	WebKey       string     `gorm:"size:64;index" json:"-"` // web shop: hash of the buyer's browser key
	CouponCode   string     `gorm:"size:32;index" json:"couponCode"`
	OrigAmount   string     `gorm:"size:32" json:"originalAmount"` // price before the coupon
	Web          bool       `gorm:"-" json:"web"`                  // bought in the web shop (set by listOrders)
	Deletable    bool       `gorm:"-" json:"deletable"`            // the admin may delete it (set by listOrders)
}

// Ticket is a support request from a user. Status: open (waiting for an
// admin), answered (waiting for the user), closed.
type Ticket struct {
	ID          string     `gorm:"primaryKey;size:32" json:"id"`
	No          int64      `gorm:"uniqueIndex" json:"no"` // short number shown to people
	UserID      string     `gorm:"size:32;index" json:"userId"`
	Subject     string     `gorm:"size:120" json:"subject"`
	Status      string     `gorm:"size:16;index" json:"status"`
	UserUnread  bool       `json:"userUnread"`  // an admin reply the user has not opened
	AdminUnread bool       `json:"adminUnread"` // a user message no admin has opened
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `gorm:"index" json:"updatedAt"`
	ClosedAt    *time.Time `json:"closedAt"`
	Username    string     `gorm:"-" json:"username,omitempty"`
}

// TicketMessage is one message in a ticket.
type TicketMessage struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	TicketID  string    `gorm:"size:32;index" json:"ticketId"`
	Admin     bool      `json:"admin"`                 // written by an admin
	Author    string    `gorm:"size:64" json:"author"` // admin name, or the username
	Body      string    `gorm:"type:text" json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

// Coupon is a discount code for the shop: a percentage off, or a fixed
// amount off in each currency. Used counts paid orders.
type Coupon struct {
	Code      string     `gorm:"primaryKey;size:32" json:"code"`
	Name      string     `gorm:"size:64" json:"name"`
	Percent   int        `json:"percent"` // 1–100; 0 = fixed amounts below
	OffCNY    float64    `json:"offCny"`
	OffUSDT   float64    `json:"offUsdt"`
	OffStars  int        `json:"offStars"`
	PlanIDs   string     `gorm:"type:text" json:"-"` // JSON list; empty = every plan
	Plans     bool       `json:"plans"`              // usable for plans
	Packs     bool       `json:"packs"`              // usable for traffic packs
	MaxUses   int        `json:"maxUses"`            // 0 = unlimited
	PerUser   int        `json:"perUser"`            // 0 = unlimited
	Used      int        `json:"used"`
	StartsAt  *time.Time `json:"startsAt"`
	ExpiresAt *time.Time `json:"expiresAt"`
	Enabled   bool       `json:"enabled"`
	CreatedBy string     `gorm:"size:64" json:"createdBy"`
	CreatedAt time.Time  `json:"createdAt"`
	PlanList  []string   `gorm:"-" json:"planIds"`
}

// CouponUse records one paid order that used a coupon.
type CouponUse struct {
	ID         string    `gorm:"primaryKey;size:32" json:"id"`
	Code       string    `gorm:"size:32;index" json:"code"`
	OrderID    string    `gorm:"size:32;uniqueIndex" json:"orderId"`
	UserID     string    `gorm:"size:32;index" json:"userId"`
	TelegramID int64     `gorm:"index" json:"telegramId"`
	WebKey     string    `gorm:"size:64;index" json:"-"`
	CreatedAt  time.Time `json:"createdAt"`
}

// RedeemCode is a prepaid code for a plan or a traffic pack, sold
// elsewhere and redeemed in the bot.
type RedeemCode struct {
	Code      string     `gorm:"primaryKey;size:32" json:"code"`
	PlanID    string     `gorm:"size:32;index" json:"planId"`
	PackID    string     `gorm:"size:32" json:"packId"` // set for a traffic pack code (PlanID empty)
	Batch     string     `gorm:"size:64;index" json:"batch"`
	CreatedBy string     `gorm:"size:64" json:"createdBy"`
	ExpiresAt *time.Time `json:"expiresAt"`
	UsedBy    string     `gorm:"size:32" json:"usedBy"` // user id
	UsedAt    *time.Time `gorm:"index" json:"usedAt"`
	CreatedAt time.Time  `json:"createdAt"`
}

// TrafficPack is extra traffic sold on top of a plan (professional
// edition). It adds to the account's quota until the period ends.
type TrafficPack struct {
	ID         string         `gorm:"primaryKey;size:32" json:"id"`
	Name       string         `gorm:"size:64" json:"name"`
	Traffic    int64          `json:"traffic"` // bytes
	PlanIDs    JSON[[]string] `json:"planIds"` // plans that may buy it; empty = any user with a traffic quota
	Sale       bool           `json:"sale"`
	PriceStars int            `json:"priceStars"`
	PriceCNY   float64        `json:"priceCny"`
	PriceUSDT  float64        `json:"priceUsdt"`
	Sort       int            `json:"sort"`
	CreatedAt  time.Time      `json:"createdAt"`
}

// PlanNodeRate is a plan's own traffic multiplier on one node (professional
// edition), replacing the node's rate for the plan's users.
type PlanNodeRate struct {
	PlanID string  `gorm:"primaryKey;size:32"`
	NodeID string  `gorm:"primaryKey;size:32;index"`
	Rate   float64 `gorm:"not null"`
}

// PlanNodeLimit is a plan's per-node traffic cap for its users,
// materialised into UserNodeQuota.Limit when the plan applies. Only
// non-zero rows are stored: no row = the node is uncapped for the plan.
type PlanNodeLimit struct {
	PlanID string `gorm:"primaryKey;size:32"`
	NodeID string `gorm:"primaryKey;size:32;index"`
	Limit  int64  `gorm:"not null"` // bytes per period, counted after the node multiplier
}

// USDTReservation prevents independent panel instances from quoting the same
// amount at the same address while a payment may still arrive. Paid/cancelled
// orders keep their reservation until the matching window has passed.
type USDTReservation struct {
	Chain   string    `gorm:"primaryKey;size:16"`
	Address string    `gorm:"primaryKey;size:128"`
	Amount  string    `gorm:"primaryKey;size:32"`
	OrderID string    `gorm:"size:32;uniqueIndex"`
	Until   time.Time `gorm:"index"`
}

// VPNCa is the panel-wide OpenVPN certificate authority (design
// openvpn-module D5): a single row, created lazily on first use. The
// CA key is Box-sealed; SerialNext is informational (serials are
// random 128-bit values, collisions are not a practical concern).
type VPNCa struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	CertPEM   string    `gorm:"type:text" json:"certPem"`
	KeyEnc    string    `gorm:"type:text" json:"-"`
	CreatedAt time.Time `json:"createdAt"`
	// Cached CRL (design openvpn-module §6): rebuilt only when the
	// revoked set changes or the cached list nears expiry, so spec
	// builds stay byte-stable and nodes are not restarted by CRL
	// timestamp churn.
	CRLPEM        string    `gorm:"column:crl_pem;type:text" json:"-"`
	CRLSetHash    string    `gorm:"column:crl_set_hash;size:64" json:"-"`
	CRLNextUpdate time.Time `gorm:"column:crl_next_update" json:"-"`
}

// UserOVPNCert is one issued OpenVPN client certificate (design
// openvpn-module §6). DeviceID/DeviceName carry the per-device model
// (design openvpn-devices): empty DeviceID means the user's default
// device, whose certificate CN is the bare VPN username; a non-empty
// DeviceID (8 lowercase hex) is encoded into the CN as
// "<VPNUsername>~<DeviceID>". DeviceName is display-only and never
// enters the CN. Batch 0 of that design only fixes the model —
// issuance still creates default-device certificates only.
type UserOVPNCert struct {
	ID             string     `gorm:"primaryKey;size:32" json:"id"`
	UserID         string     `gorm:"size:32;index" json:"userId"`
	DeviceID       string     `gorm:"size:64" json:"deviceId,omitempty"`
	DeviceName     string     `gorm:"size:128" json:"deviceName,omitempty"`
	Serial         string     `gorm:"size:64;index" json:"serial"`
	CertPEM        string     `gorm:"type:text" json:"certPem"`
	KeyEnc         string     `gorm:"type:text" json:"-"`
	TLSCryptKeyEnc string     `gorm:"type:text" json:"-"`
	IssuedAt       time.Time  `json:"issuedAt"`
	ExpiresAt      time.Time  `json:"expiresAt"`
	RevokedAt      *time.Time `json:"revokedAt,omitempty"`
}

// OVPNProfileToken is a one-time, short-lived download token for a
// user's assembled .ovpn profile (portal QR delivery). Only the
// SHA-256 of the token is stored; the plaintext travels in the
// download URL the QR code carries. It is bound to one user and one
// OpenVPN inbound, expires minutes after issue and is consumed by
// the first successful download, so a photographed QR code is a
// single-use, five-minute credential — not the profile itself.
type OVPNProfileToken struct {
	ID        string `gorm:"primaryKey;size:32"`
	TokenHash string `gorm:"size:64;uniqueIndex"`
	UserID    string `gorm:"size:32;not null;index"`
	InboundID string `gorm:"size:32;not null;index"`
	// CertID binds the token to one device certificate (batch 2):
	// the token download serves exactly that certificate's profile,
	// so each device's QR code downloads its own .ovpn. Empty means
	// the default device, resolved (and auto-issued) at download
	// time exactly as before the device dimension existed.
	CertID    string     `gorm:"size:32"`
	CreatedAt time.Time  `gorm:"not null;index"`
	ExpiresAt time.Time  `gorm:"not null;index"`
	UsedAt    *time.Time `gorm:"index"`
}

// OVPNServerCert is the per-inbound OpenVPN server certificate the
// panel signs once and reuses across spec builds, so nodes are not
// restarted by certificate churn.
// OVPNStaticIP is the per-user, per-device, per-OpenVPN-inbound
// client network configuration row: the panel-allocated fixed tunnel
// address (IP, stable across rebuilds and reissues; empty until the
// inbound's static-IP switch allocates one) plus the device's
// announced subnets and per-user push options (JSON-encoded CIDR /
// IP lists, validated by the panel on write). One row per user ×
// device × inbound keeps the group-networking config next to the
// static address it shares the ccd entry with.
//
// DeviceID is the OpenVPN device dimension (design
// openvpn-devices): "" is the user's default device — every row
// written before the dimension existed belongs to it — and a
// non-empty DeviceID is the 8-hex device identifier carried in the
// device certificate's CN suffix. The key is (UserID, DeviceID),
// never a certificate row ID: reissuing a device's certificate
// replaces its UserOVPNCert row, while the device identity — and
// with it the pinned address — must survive. DeviceID joined the
// primary key in schema migration 5, which rebuilt the key on
// existing databases (AutoMigrate never changes a primary key on
// its own).
type OVPNStaticIP struct {
	UserID    string `gorm:"primaryKey;size:64"`
	DeviceID  string `gorm:"primaryKey;size:64;not null;default:''"`
	InboundID string `gorm:"primaryKey;size:64;index"`
	IP        string `gorm:"size:45"`
	// Subnets are the LAN CIDRs behind this user's client announced
	// into the tunnel (iroute). PushRoutes / PushDNS are extra
	// per-user push options rendered into the user's ccd entry.
	Subnets    string `gorm:"type:text" json:"-"`
	PushRoutes string `gorm:"type:text" json:"-"`
	PushDNS    string `gorm:"type:text" json:"-"`
	CreatedAt  time.Time
}

type OVPNServerCert struct {
	InboundID string    `gorm:"primaryKey;size:32" json:"inboundId"`
	Serial    string    `gorm:"size:64" json:"serial"`
	CertPEM   string    `gorm:"type:text" json:"certPem"`
	KeyEnc    string    `gorm:"type:text" json:"-"`
	ExpiresAt time.Time `json:"expiresAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// UserWGKey is one device's WireGuard keypair (design wireguard-mesh
// §3.2). The device dimension is shared with OpenVPN: the row is
// keyed (UserID, DeviceID) exactly like the device's UserOVPNCert
// rows — "" is the default device, a non-empty DeviceID is the same
// 8-hex identifier — so one physical device holds one row here and
// its certificates there, under a single display name. There is one
// row per device (not one per issuance as with certificates):
// reissuing replaces the key material in place and clears
// RevokedAt, because a WireGuard peer has no serial / CRL machinery
// to keep history for — the public key IS the identity, and the
// roster only needs the live key plus the revocation fact. For
// panel-generated keys the private key and the preshared key are
// sealed at rest; neither ever leaves the server except inside the
// device's own rendered client config (batch 1) or a node spec.
// Self-built-client devices (KeySource "client", design
// wireguard-p2p-client §4) invert this: the private key never
// leaves the device, only the public key and the client-generated
// PSK (sealed in PskEnc, needed by the hub side) are stored.
type UserWGKey struct {
	UserID     string `gorm:"primaryKey;size:64" json:"userId"`
	DeviceID   string `gorm:"primaryKey;size:64;not null;default:''" json:"deviceId,omitempty"`
	PubKey     string `gorm:"size:64;index" json:"pubKey"`
	PrivKeyEnc string `gorm:"type:text" json:"-"`
	PskEnc     string `gorm:"type:text" json:"-"`
	// KeySource is the credential provenance (design
	// wireguard-p2p-client §4, D3): "panel" keys are generated by
	// the panel (PrivKeyEnc populated, .conf downloadable);
	// "client" keys belong to the self-built desktop client, which
	// generated the keypair on-device and registered only the
	// public half — PrivKeyEnc stays empty and no config can be
	// rendered for such a device. Rows written before this column
	// existed read back as "panel" (the column default).
	KeySource string `gorm:"size:16;not null;default:'panel'" json:"keySource"`
	// DeviceName is the shared device display name (batch 1): the
	// same (UserID, DeviceID) names the user's OpenVPN device, and
	// renames go through one panel helper that keeps both in sync.
	DeviceName string     `gorm:"size:128" json:"deviceName,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

// WGProfileToken is the WireGuard twin of OVPNProfileToken (design
// wireguard-mesh §6): a one-time, short-lived download token for a
// client .conf. Only the SHA-256 hash is stored; the token binds
// (user, inbound, device) and the download serves exactly that
// device's key material.
type WGProfileToken struct {
	ID        string `gorm:"primaryKey;size:32"`
	TokenHash string `gorm:"size:64;uniqueIndex"`
	UserID    string `gorm:"size:32;not null;index"`
	InboundID string `gorm:"size:32;not null;index"`
	DeviceID  string `gorm:"size:64;not null;default:''"`
	// PubKey binds the token to the exact key material live at
	// mint time (the twin of OVPNProfileToken's CertID binding):
	// a reissue rotates the key, so a link minted before it dies
	// instead of silently serving the new material.
	PubKey    string     `gorm:"size:64"`
	CreatedAt time.Time  `gorm:"not null;index"`
	ExpiresAt time.Time  `gorm:"not null;index"`
	UsedAt    *time.Time `gorm:"index"`
}

// WGStaticIP is the WireGuard twin of OVPNStaticIP (design
// wireguard-mesh §4.1): one row per user × device × WireGuard
// inbound holding the panel-allocated fixed tunnel address (empty
// until the allocator runs) and the subnets the device announces
// into the mesh (JSON-encoded CIDR list, validated by the panel on
// write, rendered into the peer's AllowedIPs). The key is
// (UserID, DeviceID, InboundID) — never a key-row reference — so
// reissuing a device's keypair keeps its address. Revoking a
// device deletes its rows on every inbound (the #708 release
// rule), returning the addresses to the pools.
type WGStaticIP struct {
	UserID    string `gorm:"primaryKey;size:64"`
	DeviceID  string `gorm:"primaryKey;size:64;not null;default:''"`
	InboundID string `gorm:"primaryKey;size:64;index"`
	IP        string `gorm:"size:45"`
	Subnets   string `gorm:"type:text" json:"-"`
	CreatedAt time.Time
}

// WGRegCode is a one-time code for the self-built WireGuard
// client. Two kinds share the table (design wireguard-p2p-client
// §5 D4 and remote-desktop §4): a registration code (Kind
// "reg_code", rows minted before the column existed carry "") is
// minted in the portal / admin UI and typed into the desktop
// client; an authorization code (Kind "auth_code") is issued on
// the browser authorization page after the signed-in user approves
// the device. Either kind is exchanged — together with the
// client's self-generated public key and PSK — for a device token.
// Only the SHA-256 hash is stored; a code lives 10 minutes, is
// single-use, and minting a fresh one voids the user's previous
// unused codes of the same kind. BindPubHash pins an authorization
// code to the public key the user approved (SHA-256 of the key
// text); the exchange must present the same key. It is empty for
// registration codes and for keyless approvals.
type WGRegCode struct {
	ID          string     `gorm:"primaryKey;size:32"`
	CodeHash    string     `gorm:"size:64;uniqueIndex"`
	UserID      string     `gorm:"size:32;not null;index"`
	Kind        string     `gorm:"size:16;not null;default:''"`
	BindPubHash string     `gorm:"size:64;not null;default:''"`
	CreatedAt   time.Time  `gorm:"not null;index"`
	ExpiresAt   time.Time  `gorm:"not null;index"`
	UsedAt      *time.Time `gorm:"index"`
}

// WGDeviceToken is a self-built client's long-lived credential for
// the control-plane API (design wireguard-p2p-client §5). Only the
// SHA-256 hash is stored. The token authenticates exactly one
// device (UserID, DeviceID); it cannot sign in to the portal or
// call the admin API. Revoking the device's key revokes its tokens
// with it; a client logout revokes only the token. IssuedVia
// records which one-time code kind minted the token (registration
// code or browser authorization code); it is audit metadata only —
// both paths share this table and its revocation semantics.
type WGDeviceToken struct {
	ID         string     `gorm:"primaryKey;size:32"`
	TokenHash  string     `gorm:"size:64;uniqueIndex"`
	UserID     string     `gorm:"size:64;not null;index"`
	DeviceID   string     `gorm:"size:64;not null;default:''"`
	IssuedVia  string     `gorm:"size:16;not null;default:''" json:"-"` // "reg_code" | "auth_code"; "" for rows minted before the column existed
	CreatedAt  time.Time  `gorm:"not null"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

// WGPeerPSK is the pairwise preshared key for one direct
// (peer-to-peer) WireGuard link between two self-built-client
// devices on one inbound (design wireguard-p2p-client §5): direct
// peers need a PSK both ends share, and neither device's own PSK
// may be reused for it — that one is the device↔hub secret and is
// never handed to another user. The panel brokers a dedicated key
// per (inbound, device pair); the pair is stored canonically
// (Lo sorts before Hi by user then device) and the sealed value is
// only ever returned to the two parties of the pair, inside peer
// sync, and only while the inbound allows direct connections.
type WGPeerPSK struct {
	InboundID  string `gorm:"primaryKey;size:64"`
	LoUserID   string `gorm:"primaryKey;size:64"`
	LoDeviceID string `gorm:"primaryKey;size:64;not null;default:''"`
	HiUserID   string `gorm:"primaryKey;size:64"`
	HiDeviceID string `gorm:"primaryKey;size:64;not null;default:''"`
	PskEnc     string `gorm:"type:text" json:"-"`
	CreatedAt  time.Time
}

// OVPNCertAlert records that one expiry warning tier was already sent
// for one OpenVPN certificate subject, so the hourly scan never sends
// the same tier twice for the same expiry. Subject is "user:<certID>",
// "ca:default", "ca:previous" or "server:<inboundID>"; Tier is 30 or 7
// (days). A reissue changes ExpiresAt, which no longer matches the
// recorded row, so the new certificate warns on its own schedule.
type OVPNCertAlert struct {
	Subject   string    `gorm:"primaryKey;size:80"`
	Tier      int       `gorm:"primaryKey"`
	ExpiresAt time.Time // expiry the sent warning referred to
	SentAt    time.Time
}
