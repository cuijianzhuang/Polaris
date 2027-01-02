package store

import "time"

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
