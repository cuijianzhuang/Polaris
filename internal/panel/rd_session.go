package panel

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Remote desktop signalling (design docs/design/remote-desktop.md
// §10, batch R0 — panel side only). The session endpoints ride the
// C0 control plane: device-token auth (wgClientAuth), the same
// no-clue refusals for unknown targets, and a long-poll inbox in
// the wgClientPeers shape. The panel brokers consent and keeps the
// ledger; media flows over the tunnels and never comes near here.
//
//	GET  /wg-client/rd/settings    own host declaration
//	POST /wg-client/rd/settings    declare allow-host / consent grade / credentials
//	GET  /wg-client/rd/hosts       hosts this device may ask to control
//	POST /wg-client/rd/sessions    initiate (controller)
//	POST /wg-client/rd/connect     initiate by device ID alone (owner resolved)
//	POST /wg-client/rd/sessions/:id/respond   host accept / reject
//	POST /wg-client/rd/sessions/:id/end       either party closes
//	POST /wg-client/rd/sessions/:id/report    report the media path taken
//	POST /wg-client/rd/sessions/:id/display   switch display (R2, rd_r2r3.go)
//	POST /wg-client/rd/sessions/:id/transfers propose a file transfer (R3)
//	GET  /wg-client/rd/sessions/:id/transfers the session's transfer ledger
//	POST /wg-client/rd/transfers/:tid/respond   receiver accepts / refuses
//	POST /wg-client/rd/transfers/:tid/complete  outcome + byte-count report
//	GET  /wg-client/rd/inbox       long-poll event feed (both roles)
//	GET  /rd-sessions              admin read-only ledger (session = audit)
//
// Consent grades (design §10, D5).
const (
	rdConsentConfirm  = "confirm"
	rdConsentPassword = "password"
	rdConsentTempCode = "tempcode"
)

// Session statuses (store.RDSession).
const (
	rdStatusPending    = "pending"
	rdStatusAccepted   = "accepted"
	rdStatusRejected   = "rejected"
	rdStatusTimeout    = "timeout"
	rdStatusEnded      = "ended"
	rdStatusTerminated = "terminated"
)

// rdPendingTimeout is the design's consent window: a pending
// request the host does not answer within 30s is refused as a
// timeout, so a controller never waits on an absent human.
const rdPendingTimeout = 30 * time.Second

// rdFail writes a control-plane refusal with a stable machine code
// (the C0 endpoints' {error, code} shape).
func rdFail(c *gin.Context, status int, code, msg string) {
	c.JSON(status, gin.H{"error": msg, "code": code})
}

// --- Host declaration (RDDevice) -----------------------------------

func (s *Server) rdDeviceRow(userID, deviceID string) (*store.RDDevice, error) {
	var row store.RDDevice
	err := s.st.DB.Where("user_id = ? AND device_id = ?", userID, deviceID).First(&row).Error
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// rdConsentMode resolves a device row's consent grade: an
// undeclared device (or an empty grade) is the design default,
// confirm every time.
func rdConsentMode(d *store.RDDevice) string {
	if d == nil || d.ConsentMode == "" {
		return rdConsentConfirm
	}
	return d.ConsentMode
}

func (s *Server) rdSettingsView(u *store.User, deviceID string) (gin.H, error) {
	dev, err := s.rdDeviceRow(u.ID, deviceID)
	if err != nil {
		return nil, err
	}
	out := gin.H{
		"allowHost": false, "consentMode": rdConsentConfirm,
		"hasAccessPassword": false, "tempCodeExpiresAt": nil,
		"capabilities": nil,
	}
	if dev != nil {
		out["allowHost"] = dev.AllowHost
		out["consentMode"] = rdConsentMode(dev)
		out["hasAccessPassword"] = dev.AccessPassHash != ""
		out["tempCodeExpiresAt"] = dev.TempCodeExpiresAt
		out["capabilities"] = rdCapsView(dev)
		out["updatedAt"] = dev.UpdatedAt
	}
	return out, nil
}

// rdClientGetSettings is GET /wg-client/rd/settings.
func (s *Server) rdClientGetSettings(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	view, err := s.rdSettingsView(u, key.DeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// rdClientUpdateSettings is POST /wg-client/rd/settings: the host
// client declares its remote-desktop posture — the allow-host
// switch, its consent grade, and the verification material for the
// password / tempcode grades. Secrets arrive once and are stored
// only as hashes (bcrypt for the long-lived access password, the
// panel's SHA-256 token hash for the short-lived code).
func (s *Server) rdClientUpdateSettings(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	var req struct {
		AllowHost           *bool                 `json:"allowHost"`
		ConsentMode         *string               `json:"consentMode"`
		AccessPassword      *string               `json:"accessPassword"`
		ClearAccessPassword bool                  `json:"clearAccessPassword"`
		TempCode            *string               `json:"tempCode"`
		TempCodeMinutes     *int                  `json:"tempCodeMinutes"`
		ClearTempCode       bool                  `json:"clearTempCode"`
		Capabilities        *store.RDCapabilities `json:"capabilities"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	dev, err := s.rdDeviceRow(u.ID, key.DeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	if dev == nil {
		dev = &store.RDDevice{UserID: u.ID, DeviceID: key.DeviceID}
	}
	if req.AllowHost != nil {
		dev.AllowHost = *req.AllowHost
	}
	if req.Capabilities != nil {
		// A present capabilities object replaces the report
		// wholesale (the client re-declares its full set on
		// start and on change); absent means "no news", which
		// for a v1 client is forever.
		if err := validRDCapabilities(req.Capabilities); err != nil {
			badRequest(c, err)
			return
		}
		caps := *req.Capabilities
		if caps.Displays == nil {
			caps.Displays = []store.RDDisplay{}
		}
		dev.Capabilities = store.NewJSON(caps)
		dev.CapsReported = true
	}
	if req.ConsentMode != nil {
		switch *req.ConsentMode {
		case "", rdConsentConfirm, rdConsentPassword, rdConsentTempCode:
			dev.ConsentMode = *req.ConsentMode
		default:
			badRequest(c, fmt.Errorf("未知的同意模式 %q", *req.ConsentMode))
			return
		}
	}
	if req.ClearAccessPassword {
		dev.AccessPassHash = ""
	}
	if req.AccessPassword != nil {
		pw := *req.AccessPassword
		if len(pw) < 4 || len(pw) > 128 {
			badRequest(c, fmt.Errorf("访问密码长度需在 4–128 之间"))
			return
		}
		h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			serverError(c, err)
			return
		}
		dev.AccessPassHash = string(h)
	}
	if req.ClearTempCode {
		dev.TempCodeHash, dev.TempCodeExpiresAt = "", nil
	}
	if req.TempCode != nil {
		code := strings.TrimSpace(*req.TempCode)
		if len(code) < 4 || len(code) > 12 {
			badRequest(c, fmt.Errorf("临时验证码长度需在 4–12 之间"))
			return
		}
		mins := 10
		if req.TempCodeMinutes != nil {
			mins = *req.TempCodeMinutes
		}
		if mins < 1 {
			mins = 1
		}
		if mins > 60 {
			mins = 60
		}
		exp := time.Now().UTC().Add(time.Duration(mins) * time.Minute)
		dev.TempCodeHash, dev.TempCodeExpiresAt = hashToken(code), &exp
	}
	if rdConsentMode(dev) == rdConsentPassword && dev.AccessPassHash == "" {
		badRequest(c, fmt.Errorf("无人值守模式需要先设置访问密码"))
		return
	}
	dev.UpdatedAt = time.Now().UTC()
	if err := s.st.DB.Save(dev).Error; err != nil {
		serverError(c, err)
		return
	}
	s.audit("wg-client", "rd.settings_update", u.Username,
		fmt.Sprintf("远程桌面被控声明更新，设备 %s：允许被控 %v，同意模式 %s", key.DeviceID, dev.AllowHost, rdConsentMode(dev)),
		clientIP(c.Request))
	view, err := s.rdSettingsView(u, key.DeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// --- Access-password strike guard ----------------------------------

// rdPwGuard bounds unattended-password guessing the way the panel
// bounds logins: five failures inside fifteen minutes lock the
// host device's password grade for fifteen minutes. In-memory on
// purpose (a restart forgiving strikes is acceptable; the
// per-token rate limit in wgClientAuth still applies on top).
type rdPwGuard struct {
	mu     sync.Mutex
	fails  map[string][]time.Time
	locked map[string]time.Time
}

func (s *Server) rdPw() *rdPwGuard {
	s.rdPwMu.Lock()
	defer s.rdPwMu.Unlock()
	if s.rdPwG == nil {
		s.rdPwG = &rdPwGuard{fails: map[string][]time.Time{}, locked: map[string]time.Time{}}
	}
	return s.rdPwG
}

func rdPwKey(userID, deviceID string) string { return userID + "\x00" + deviceID }

func (g *rdPwGuard) lockedOut(key string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	until, ok := g.locked[key]
	return ok && now.Before(until)
}

func (g *rdPwGuard) fail(key string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	cut := now.Add(-15 * time.Minute)
	kept := g.fails[key][:0]
	for _, at := range g.fails[key] {
		if at.After(cut) {
			kept = append(kept, at)
		}
	}
	kept = append(kept, now)
	g.fails[key] = kept
	if len(kept) >= 5 {
		g.locked[key] = now.Add(15 * time.Minute)
		delete(g.fails, key)
	}
}

func (g *rdPwGuard) clear(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.fails, key)
	delete(g.locked, key)
}

// --- Lazy convergence ----------------------------------------------

// rdConvergeSession folds the time- and validity-driven transitions
// into one live session row and persists it when it changed
// (design §10: no session-level state machine service — the
// transitions ride the parties' next signalling interactions). A
// pending request older than the consent window times out; a live
// session whose either party lost their account standing or their
// entitlement is terminated with the reason recorded.
func (s *Server) rdConvergeSession(sess *store.RDSession, now time.Time) {
	if sess.Status != rdStatusPending && sess.Status != rdStatusAccepted {
		return
	}
	finish := func(status, reason string) {
		sess.Status, sess.Reason = status, reason
		sess.EndedAt, sess.UpdatedAt = &now, now
		_ = s.st.DB.Save(sess).Error
	}
	if sess.Status == rdStatusPending && now.Sub(sess.CreatedAt) > rdPendingTimeout {
		finish(rdStatusTimeout, "consent_timeout")
		return
	}
	for _, uid := range []string{sess.ControllerUserID, sess.HostUserID} {
		var u store.User
		if err := s.st.DB.First(&u, "id = ?", uid).Error; err != nil || !rdAccountOK(&u) {
			finish(rdStatusTerminated, "account_disabled")
			return
		}
		if !userRDAllowed(&u, now) {
			finish(rdStatusTerminated, "entitlement_lost")
			return
		}
	}
}

// rdConvergeUserSessions converges every live session the user
// takes part in — the read-side sweep behind counts and inboxes.
func (s *Server) rdConvergeUserSessions(userID string, now time.Time) {
	var rows []store.RDSession
	s.st.DB.Where("status IN ? AND (controller_user_id = ? OR host_user_id = ?)",
		[]string{rdStatusPending, rdStatusAccepted}, userID, userID).Find(&rows)
	for i := range rows {
		s.rdConvergeSession(&rows[i], now)
	}
}

// rdConvergeLive converges every live session panel-wide (the
// admin ledger's read sweep; live sets are small by construction —
// the concurrency caps bound them per user).
func (s *Server) rdConvergeLive(now time.Time) {
	var rows []store.RDSession
	s.st.DB.Where("status IN ?", []string{rdStatusPending, rdStatusAccepted}).Find(&rows)
	for i := range rows {
		s.rdConvergeSession(&rows[i], now)
	}
}

// rdLiveCount counts the user's live sessions, controller and host
// roles merged (design §5), after converging them.
func (s *Server) rdLiveCount(userID string, now time.Time) int64 {
	s.rdConvergeUserSessions(userID, now)
	var n int64
	s.st.DB.Model(&store.RDSession{}).
		Where("status IN ? AND (controller_user_id = ? OR host_user_id = ?)",
			[]string{rdStatusPending, rdStatusAccepted}, userID, userID).Count(&n)
	return n
}
