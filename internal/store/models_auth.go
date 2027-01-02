package store

import "time"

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
