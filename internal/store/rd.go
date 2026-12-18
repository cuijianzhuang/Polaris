package store

import "time"

// Remote desktop (design docs/design/remote-desktop.md, batch R0):
// the panel carries the entitlement, the per-device host
// declaration and the session ledger / signalling state. Media
// never touches the panel; the desktop client that hosts and
// controls arrives in later batches.

// RDEntitlement is what a plan grants for remote desktop; users
// hold a copy, applied with the plan. The shape mirrors
// GameEntitlement: a template struct embedded in the plan group and
// materialised onto the user by applyPlan, with the owning source
// tracked beside it on the user row (RDSource / RDExpireAt).
type RDEntitlement struct {
	// RDEnabled is the plan switch "允许远程桌面": while false the
	// plan carries no remote-desktop entitlement at all (the
	// design's default-off posture, §5).
	RDEnabled bool `json:"rd_enabled"`
	// RDMaxSessions caps the user's concurrent remote-desktop
	// sessions, controller and host roles counted together
	// (design §5). 0 = the design default (2), resolved by the
	// panel's entitlement helper rather than stored expanded, so
	// raising the default later reaches existing plans.
	RDMaxSessions int `json:"rd_max_sessions"`
}

// HasRD reports whether the entitlement grants any remote desktop.
func (e *RDEntitlement) HasRD() bool { return e.RDEnabled }

// RDDisplay is one capturable display in a host's capability
// report (batch R2): the client enumerates its monitors and the
// controller picks among them by ID.
type RDDisplay struct {
	ID      string `json:"id"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Primary bool   `json:"primary"`
}

// RDCapabilities is a host device's R2/R3 capability report: the
// display list (R2 multi-display), whether file transfer is
// implemented (R3) and whether an audio track can be produced
// (R3). It is a negotiation input only — the panel stores the
// latest report, hands it to controllers, and validates session
// requests against it; media itself never comes near the panel.
// A device that never reported capabilities (CapsReported false)
// is a v1 client: single implicit display, no file transfer, no
// audio, and every R2/R3 request degrades to that.
type RDCapabilities struct {
	Displays     []RDDisplay `json:"displays"`
	FileTransfer bool        `json:"fileTransfer"`
	Audio        bool        `json:"audio"`
}

// RDDevice is one device's remote-desktop declaration, as last
// reported by the self-built client on that device (design §3 D2,
// §10 D5). The panel stores only the latest declaration; the
// client re-declares on start and on change. A device with no row
// (or AllowHost false) is never controllable.
type RDDevice struct {
	UserID   string `gorm:"primaryKey;size:64" json:"userId"`
	DeviceID string `gorm:"primaryKey;size:64;not null;default:''" json:"deviceId"`
	// AllowHost is the host-side local switch "允许被远程控制":
	// default off, and group reachability alone never implies it.
	AllowHost bool `json:"allowHost"`
	// ConsentMode is the device's consent grade: "" / "confirm"
	// (every time, the default), "password" (unattended access
	// password), "tempcode" (one-time temporary code).
	ConsentMode string `gorm:"size:16" json:"consentMode"`
	// AccessPassHash is the bcrypt hash of the unattended access
	// password (unattended grade only) — verification material,
	// never the password itself, never returned.
	AccessPassHash string `gorm:"size:128" json:"-"`
	// TempCodeHash is the SHA-256 hash of the live temporary code
	// (the same hash discipline as the panel's other one-time
	// codes); the code is short-lived and single-use.
	TempCodeHash      string     `gorm:"size:64" json:"-"`
	TempCodeExpiresAt *time.Time `json:"tempCodeExpiresAt,omitempty"`
	// CapsReported distinguishes "client reported an (even empty)
	// capability set" from "v1 client that never heard of R2/R3";
	// Capabilities holds the latest report as a JSON column.
	CapsReported bool                 `json:"-"`
	Capabilities JSON[RDCapabilities] `gorm:"type:text" json:"-"`
	UpdatedAt    time.Time            `json:"updatedAt"`
}

// RDSession is one remote-desktop session's signalling record and
// audit row in one (design §10: the session ledger IS the audit —
// who, which devices, when, how long, which consent grade, which
// path, and why it was refused or ended). Initiation attempts that
// fail a pre-check after both parties are known are recorded too,
// as rejected rows that were never presented to the host
// (Presented false), so a refusal leaves the same trail as a
// session.
type RDSession struct {
	ID                 string `gorm:"primaryKey;size:32" json:"id"`
	ControllerUserID   string `gorm:"size:64;not null;index" json:"controllerUserId"`
	ControllerDeviceID string `gorm:"size:64;not null;default:''" json:"controllerDeviceId"`
	HostUserID         string `gorm:"size:64;not null;index" json:"hostUserId"`
	HostDeviceID       string `gorm:"size:64;not null;default:''" json:"hostDeviceId"`
	InboundID          string `gorm:"size:64;index" json:"inboundId"`
	// Path is the transport the media actually took: "" until a
	// party reports it, then "wg-direct" / "wg-relay" on a
	// WireGuard inbound; an OpenVPN session is "ovpn-relay" from
	// creation (that path has no direct mode).
	Path        string `gorm:"size:16" json:"path"`
	ConsentMode string `gorm:"size:16" json:"consentMode"` // confirm / password / tempcode ("" when refused before consent)
	// DisplayID is the display the session is currently capturing
	// (R2): the negotiated pick at initiation — the host's primary
	// display when the controller named none — updated by every
	// mid-session switch; DisplaySwitches counts those switches.
	// "" for sessions whose host reported no displays (v1 hosts).
	DisplayID       string `gorm:"size:64" json:"displayId"`
	DisplaySwitches int    `json:"displaySwitches"`
	// AudioEnabled is the negotiated audio outcome (R3): the
	// controller asked for an audio track AND the host reported
	// the audio capability. The track itself rides WebRTC; the
	// ledger only remembers that it was on.
	AudioEnabled bool `json:"audioEnabled"`
	// Status: pending / accepted / rejected / timeout / ended /
	// terminated. Terminated is the panel-forced close (account
	// disabled, entitlement lost, controller cancelling a pending
	// request); ended is a party's normal close of a live session.
	Status    string     `gorm:"size:16;not null;index" json:"status"`
	Reason    string     `gorm:"size:255" json:"reason,omitempty"` // refusal / termination reason code or note
	Presented bool       `json:"presented"`                        // reached the host (pending, or auto-accepted under password / tempcode)
	CreatedAt time.Time  `gorm:"not null;index" json:"createdAt"`
	StartedAt *time.Time `json:"startedAt,omitempty"` // consent granted
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// RDFileTransfer is one in-session file transfer's signalling
// record (batch R3): proposal, the peer's answer and the
// completion report, with metadata only — file bytes move over
// the session's data channel between the two clients and never
// pass through the panel. A proposal the panel itself refuses
// (host without the file-transfer capability, size over the
// configured cap) is still written, as a rejected row, so the
// refusal leaves the same trail as the transfer would have.
type RDFileTransfer struct {
	ID           string `gorm:"primaryKey;size:32" json:"id"`
	SessionID    string `gorm:"size:32;not null;index" json:"sessionId"`
	FromUserID   string `gorm:"size:64;not null" json:"fromUserId"`
	FromDeviceID string `gorm:"size:64;not null;default:''" json:"fromDeviceId"`
	ToUserID     string `gorm:"size:64;not null" json:"toUserId"`
	ToDeviceID   string `gorm:"size:64;not null;default:''" json:"toDeviceId"`
	// Direction is where the file lands: "to_host" (the
	// controller sends, the host receives) or "to_controller".
	// The proposer is always the sender.
	Direction string `gorm:"size:16" json:"direction"`
	FileName  string `gorm:"size:255" json:"fileName"`
	Size      int64  `json:"size"`
	SHA256    string `gorm:"size:64" json:"sha256"`
	// Status: proposed / accepted / rejected / completed /
	// failed. Rejected covers both the receiver's refusal and
	// the panel's own pre-check refusals (Reason tells which).
	Status string `gorm:"size:16;not null;index" json:"status"`
	Reason string `gorm:"size:255" json:"reason,omitempty"`
	// BytesTransferred is what the completion report claims
	// actually moved (the panel cannot observe the data channel;
	// the report is the record).
	BytesTransferred int64      `json:"bytesTransferred"`
	CreatedAt        time.Time  `gorm:"not null;index" json:"createdAt"`
	EndedAt          *time.Time `json:"endedAt,omitempty"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}
