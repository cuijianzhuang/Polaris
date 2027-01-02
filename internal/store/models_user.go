package store

import (
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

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
	// EmailVerified says the address in Email may locate the account
	// for sign-in: mailbox ownership was proven with a mail code
	// (e-mail registration, the bind flow), asserted verified by an
	// SSO provider, or assigned by an admin (create / edit / import —
	// the operator's word). The optional address typed into password
	// registration is stored unverified: it is contact information
	// only and must never locate the account for e-mail sign-in or
	// password reset until the owner proves it through the bind flow.
	// Addresses that predate the column were grandfathered verified
	// by migration 6, so no existing account lost e-mail sign-in.
	EmailVerified bool `gorm:"column:email_verified" json:"emailVerified"`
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
