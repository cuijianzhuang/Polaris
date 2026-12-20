package panel

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"github.com/cuijianzhuang/polaris/internal/model"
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

// --- Reachability (transport resolution) ---------------------------

type rdTransport struct {
	inbound *store.Inbound
	kind    string // "wg" | "ovpn"
}

// rdDeviceKnown reports whether (user, device) is a real device
// identity of the user on any carriage: a WG key row, an OpenVPN
// certificate, or an RD declaration. Initiation targets that fail
// this are indistinguishable from nonexistent ones (host_not_found,
// no enumeration clues — the C0 posture).
func (s *Server) rdDeviceKnown(userID, deviceID string) (bool, error) {
	if row, err := s.wgKeyRow(userID, deviceID); err != nil {
		return false, err
	} else if row != nil {
		return true, nil
	}
	if dev, err := s.rdDeviceRow(userID, deviceID); err != nil {
		return false, err
	} else if dev != nil {
		return true, nil
	}
	certs, err := s.activeOVPNCerts(userID)
	if err != nil {
		return false, err
	}
	for _, ct := range certs {
		if ct.DeviceID == deviceID {
			return true, nil
		}
	}
	return false, nil
}

// rdWGTransport finds a WireGuard inbound carrying a session from
// the controller to the host device, or nil. The scope is the C0
// distribution scope — both users entitled, client-to-client on —
// narrowed by the batch-3 group matrix when the inbound grades it,
// because the design's reachability is what the data plane would
// actually let through (§10 step 3). The host device must hold a
// live WG key; the controller's is proven by its device token.
func (s *Server) rdWGTransport(cUser, hUser *store.User, hostDeviceID, onlyInbound string) (*store.Inbound, error) {
	hostKey, err := s.wgKeyRow(hUser.ID, hostDeviceID)
	if err != nil {
		return nil, err
	}
	if hostKey == nil || hostKey.RevokedAt != nil {
		return nil, nil
	}
	var ins []store.Inbound
	q := s.st.DB.Where("enabled = ? AND core = ?", true, model.CoreWireGuard)
	if onlyInbound != "" {
		q = q.Where("id = ?", onlyInbound)
	}
	if err := q.Order("port").Find(&ins).Error; err != nil {
		return nil, err
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	byInbound, err := s.inboundUsers(ids)
	if err != nil {
		return nil, err
	}
	entitled := func(inID, uid string) bool {
		for _, x := range byInbound[inID] {
			if x.ID == uid {
				return true
			}
		}
		return false
	}
	for i := range ins {
		in := &ins[i]
		if !entitled(in.ID, cUser.ID) || !entitled(in.ID, hUser.ID) {
			continue
		}
		m := s.toModelInbound(in)
		if !m.Protocol.WGClientToClient {
			continue
		}
		if m.Protocol.WGGroupsActive() && !m.Protocol.WGGroupPairReachable(cUser.ID, hUser.ID) {
			continue
		}
		return in, nil
	}
	return nil, nil
}

// rdPanelGroupNames returns the names of the panel user groups the
// user belongs to — the OpenVPN inter-client grading key (the same
// join spec building feeds the node adapters).
func (s *Server) rdPanelGroupNames(userID string) ([]string, error) {
	var rows []struct {
		Name string
	}
	err := s.st.DB.Table("user_groups").
		Select(`"groups".name AS name`).
		Joins(`JOIN "groups" ON "groups".id = user_groups.group_id`).
		Where("user_groups.user_id = ?", userID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r.Name)
	}
	sort.Strings(names)
	return names, nil
}

// rdOVPNTransport finds an OpenVPN inbound carrying the session,
// or nil: both devices must hold live certificates (the device
// identity on this carriage), the inbound's inter-client grade
// must not be off, and — when the grade is "group" or directional
// group rules exist — the two users must share a panel group or be
// joined by a rule in either direction (a session is bidirectional
// by nature; the node's per-direction FORWARD rules plus
// connection tracking carry the media once authorised here).
func (s *Server) rdOVPNTransport(cUser *store.User, cDeviceID string, hUser *store.User, hostDeviceID, onlyInbound string) (*store.Inbound, error) {
	hasCert := func(uid, dev string) (bool, error) {
		certs, err := s.activeOVPNCerts(uid)
		if err != nil {
			return false, err
		}
		for _, ct := range certs {
			if ct.DeviceID == dev {
				return true, nil
			}
		}
		return false, nil
	}
	for _, pair := range [][2]string{{cUser.ID, cDeviceID}, {hUser.ID, hostDeviceID}} {
		ok, err := hasCert(pair[0], pair[1])
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
	}
	var ins []store.Inbound
	q := s.st.DB.Where("enabled = ? AND core = ?", true, model.CoreOpenVPN)
	if onlyInbound != "" {
		q = q.Where("id = ?", onlyInbound)
	}
	if err := q.Order("port").Find(&ins).Error; err != nil {
		return nil, err
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	byInbound, err := s.inboundUsers(ids)
	if err != nil {
		return nil, err
	}
	entitled := func(inID, uid string) bool {
		for _, x := range byInbound[inID] {
			if x.ID == uid {
				return true
			}
		}
		return false
	}
	var cGroups, hGroups []string
	groupsLoaded := false
	for i := range ins {
		in := &ins[i]
		if !entitled(in.ID, cUser.ID) || !entitled(in.ID, hUser.ID) {
			continue
		}
		m := s.toModelInbound(in)
		grade := m.Protocol.EffectiveOVPNInterClient()
		if grade == model.OVPNInterOff {
			continue
		}
		if grade == model.OVPNInterAll && len(m.Protocol.OVPNGroupRules) == 0 {
			return in, nil
		}
		if !groupsLoaded {
			if cGroups, err = s.rdPanelGroupNames(cUser.ID); err != nil {
				return nil, err
			}
			if hGroups, err = s.rdPanelGroupNames(hUser.ID); err != nil {
				return nil, err
			}
			groupsLoaded = true
		}
		shared := false
		for _, g := range cGroups {
			if containsStr(hGroups, g) {
				shared = true
				break
			}
		}
		if shared {
			return in, nil
		}
		joined := false
		for _, r := range m.Protocol.OVPNGroupRules {
			if (containsStr(cGroups, r.From) && containsStr(hGroups, r.To)) ||
				(containsStr(hGroups, r.From) && containsStr(cGroups, r.To)) {
				joined = true
				break
			}
		}
		if joined {
			return in, nil
		}
	}
	return nil, nil
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// rdResolveTransport picks the session's carriage (design §6: the
// identity is bound, not the tunnel — WireGuard first for its
// direct-connection upside, OpenVPN as the relay-only fallback). A
// named inbound pins the carriage to it.
func (s *Server) rdResolveTransport(cUser *store.User, cDeviceID string, hUser *store.User, hostDeviceID, onlyInbound string) (*rdTransport, error) {
	if onlyInbound != "" {
		var row store.Inbound
		if err := s.st.DB.First(&row, "id = ?", onlyInbound).Error; err != nil {
			return nil, nil
		}
		switch row.Core {
		case model.CoreWireGuard:
			in, err := s.rdWGTransport(cUser, hUser, hostDeviceID, onlyInbound)
			if in == nil || err != nil {
				return nil, err
			}
			return &rdTransport{inbound: in, kind: "wg"}, nil
		case model.CoreOpenVPN:
			in, err := s.rdOVPNTransport(cUser, cDeviceID, hUser, hostDeviceID, onlyInbound)
			if in == nil || err != nil {
				return nil, err
			}
			return &rdTransport{inbound: in, kind: "ovpn"}, nil
		}
		return nil, nil
	}
	if in, err := s.rdWGTransport(cUser, hUser, hostDeviceID, ""); err != nil {
		return nil, err
	} else if in != nil {
		return &rdTransport{inbound: in, kind: "wg"}, nil
	}
	if in, err := s.rdOVPNTransport(cUser, cDeviceID, hUser, hostDeviceID, ""); err != nil {
		return nil, err
	} else if in != nil {
		return &rdTransport{inbound: in, kind: "ovpn"}, nil
	}
	return nil, nil
}

// --- Session views ---------------------------------------------------

// rdDeviceName resolves a device's display name from whichever
// credential the device holds (WG key first, then OVPN cert).
func (s *Server) rdDeviceName(userID, deviceID string) string {
	if row, err := s.wgKeyRow(userID, deviceID); err == nil && row != nil {
		return row.DeviceName
	}
	certs, err := s.activeOVPNCerts(userID)
	if err == nil {
		for _, ct := range certs {
			if ct.DeviceID == deviceID {
				return ct.DeviceName
			}
		}
	}
	return ""
}

// rdSessionViews renders session rows with the parties' usernames,
// device names and the inbound tag resolved in batch.
func (s *Server) rdSessionViews(rows []store.RDSession) []gin.H {
	userNames := map[string]string{}
	devNames := map[string]string{}
	inTags := map[string]string{}
	needUsers := map[string]bool{}
	needIns := map[string]bool{}
	for _, r := range rows {
		needUsers[r.ControllerUserID], needUsers[r.HostUserID] = true, true
		if r.InboundID != "" {
			needIns[r.InboundID] = true
		}
	}
	if len(needUsers) > 0 {
		ids := make([]string, 0, len(needUsers))
		for id := range needUsers {
			ids = append(ids, id)
		}
		var us []store.User
		s.st.DB.Select("id", "username").Where("id IN ?", ids).Find(&us)
		for _, u := range us {
			userNames[u.ID] = u.Username
		}
	}
	if len(needIns) > 0 {
		ids := make([]string, 0, len(needIns))
		for id := range needIns {
			ids = append(ids, id)
		}
		var ins []store.Inbound
		s.st.DB.Select("id", "tag").Where("id IN ?", ids).Find(&ins)
		for _, in := range ins {
			inTags[in.ID] = in.Tag
		}
	}
	// Host capabilities (R2/R3 negotiation context), resolved live
	// like the device names: a host that re-declares mid-session
	// is validated against its newest report.
	hostCaps := map[string]any{}
	{
		hostUsers := map[string]bool{}
		for _, r := range rows {
			hostUsers[r.HostUserID] = true
		}
		if len(hostUsers) > 0 {
			ids := make([]string, 0, len(hostUsers))
			for id := range hostUsers {
				ids = append(ids, id)
			}
			var devs []store.RDDevice
			s.st.DB.Where("user_id IN ?", ids).Find(&devs)
			for i := range devs {
				hostCaps[devs[i].UserID+"\x00"+devs[i].DeviceID] = rdCapsView(&devs[i])
			}
		}
	}
	out := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		ck := r.ControllerUserID + "\x00" + r.ControllerDeviceID
		hk := r.HostUserID + "\x00" + r.HostDeviceID
		for key, pair := range map[string][2]string{ck: {r.ControllerUserID, r.ControllerDeviceID}, hk: {r.HostUserID, r.HostDeviceID}} {
			if _, ok := devNames[key]; !ok {
				devNames[key] = s.rdDeviceName(pair[0], pair[1])
			}
		}
		out = append(out, gin.H{
			"id":               r.ID,
			"controllerUserId": r.ControllerUserID, "controllerUsername": userNames[r.ControllerUserID],
			"controllerDeviceId": r.ControllerDeviceID, "controllerDeviceName": devNames[ck],
			"hostUserId": r.HostUserID, "hostUsername": userNames[r.HostUserID],
			"hostDeviceId": r.HostDeviceID, "hostDeviceName": devNames[hk],
			"inboundId": r.InboundID, "inboundTag": inTags[r.InboundID],
			"path": r.Path, "consentMode": r.ConsentMode, "status": r.Status, "reason": r.Reason,
			"displayId": r.DisplayID, "displaySwitches": r.DisplaySwitches,
			"audioEnabled": r.AudioEnabled, "hostCapabilities": hostCaps[hk],
			"createdAt": r.CreatedAt, "startedAt": r.StartedAt, "endedAt": r.EndedAt,
		})
	}
	return out
}

func (s *Server) rdSessionView(sess *store.RDSession) gin.H {
	return s.rdSessionViews([]store.RDSession{*sess})[0]
}

// rdLoadSessionFor loads one session and checks the caller is one
// of its two parties (as the exact device); anything else is the
// same 404 as a nonexistent session.
func (s *Server) rdLoadSessionFor(c *gin.Context, u *store.User, deviceID string) *store.RDSession {
	var sess store.RDSession
	if err := s.st.DB.First(&sess, "id = ?", c.Param("id")).Error; err != nil {
		rdFail(c, http.StatusNotFound, "session_not_found", "会话不存在")
		return nil
	}
	party := (sess.ControllerUserID == u.ID && sess.ControllerDeviceID == deviceID) ||
		(sess.HostUserID == u.ID && sess.HostDeviceID == deviceID)
	if !party {
		rdFail(c, http.StatusNotFound, "session_not_found", "会话不存在")
		return nil
	}
	return &sess
}

// --- Initiation ------------------------------------------------------

// rdClientCreateSession is POST /wg-client/rd/sessions: the §10
// check table, in order — token (wgClientAuth) → both accounts →
// both entitlements → initiator concurrency (and the host's, same
// cap rule) → authorised reachability → the host's allow-host
// declaration → consent. Every refusal past target attribution is
// written into the ledger as a rejected row (design §10: refusals
// are audited too); only a target that does not exist at all
// answers without a row.
// rdCreateReq is the session-initiation body, shared by the
// hosts-list flow (host user named) and connect-by-ID (the panel
// resolves the owner from the device ID alone).
type rdCreateReq struct {
	HostUserID        string `json:"hostUserId"`
	HostDeviceID      string `json:"hostDeviceId"`
	InboundID         string `json:"inboundId"`
	AccessPassword    string `json:"accessPassword"`
	TempCode          string `json:"tempCode"`
	SelectedDisplayID string `json:"selectedDisplayId"`
	AudioEnabled      bool   `json:"audioEnabled"`
}

func (s *Server) rdClientCreateSession(c *gin.Context) {
	_, cu, ckey := s.wgClientAuth(c)
	if cu == nil {
		return
	}
	if ckey.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	var req rdCreateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	var hu store.User
	if req.HostDeviceID == "" || s.st.DB.First(&hu, "id = ?", req.HostUserID).Error != nil {
		rdFail(c, http.StatusNotFound, "host_not_found", "目标设备不存在")
		return
	}
	s.rdCreateSessionWith(c, cu, ckey, hu, req)
}

// rdCreateSessionWith runs every initiation gate for a located
// host (account, entitlement, concurrency, reachability,
// allow-host, consent) and creates the pending session.
func (s *Server) rdCreateSessionWith(c *gin.Context, cu *store.User, ckey *store.UserWGKey, hu store.User, req rdCreateReq) {
	now := time.Now().UTC()
	if hu.ID == cu.ID && req.HostDeviceID == ckey.DeviceID {
		rdFail(c, http.StatusBadRequest, "invalid_target", "不能远程控制本机")
		return
	}
	known, err := s.rdDeviceKnown(hu.ID, req.HostDeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	if !known {
		rdFail(c, http.StatusNotFound, "host_not_found", "目标设备不存在")
		return
	}
	// record writes the refusal into the ledger and answers it.
	record := func(status int, code, msg, consentMode string, tr *rdTransport) {
		sess := &store.RDSession{
			ID:               store.NewID(),
			ControllerUserID: cu.ID, ControllerDeviceID: ckey.DeviceID,
			HostUserID: hu.ID, HostDeviceID: req.HostDeviceID,
			Status: rdStatusRejected, Reason: code, ConsentMode: consentMode,
			CreatedAt: now, EndedAt: &now, UpdatedAt: now,
		}
		if tr != nil {
			sess.InboundID = tr.inbound.ID
			if tr.kind == "ovpn" {
				sess.Path = "ovpn-relay"
			}
		}
		_ = s.st.DB.Create(sess).Error
		rdFail(c, status, code, msg)
	}
	if !rdAccountOK(cu) || !rdAccountOK(&hu) {
		record(http.StatusForbidden, "account_disabled", "账号已被禁用", "", nil)
		return
	}
	if !userRDAllowed(cu, now) {
		record(http.StatusForbidden, "controller_not_entitled", "你的套餐未开通远程桌面", "", nil)
		return
	}
	if !userRDAllowed(&hu, now) {
		record(http.StatusForbidden, "host_not_entitled", "对方套餐未开通远程桌面", "", nil)
		return
	}
	// A fresh attempt at the same host device supersedes the
	// pair's accepted session: a controller that crashed or was
	// closed without ending leaves an accepted row behind, and
	// with no heartbeat it would hold a concurrency slot forever
	// (the retry then 429s against its own zombie). Pending
	// requests still count — consent may genuinely be in flight.
	s.st.DB.Model(&store.RDSession{}).
		Where("status = ? AND controller_user_id = ? AND controller_device_id = ? AND host_user_id = ? AND host_device_id = ?",
			rdStatusAccepted, cu.ID, ckey.DeviceID, hu.ID, req.HostDeviceID).
		Updates(map[string]any{"status": rdStatusEnded, "reason": "superseded", "ended_at": now, "updated_at": now})
	if s.rdLiveCount(cu.ID, now) >= int64(rdMaxSessions(cu)) {
		record(http.StatusTooManyRequests, "concurrency_limit", "你的并发会话已达上限", "", nil)
		return
	}
	if s.rdLiveCount(hu.ID, now) >= int64(rdMaxSessions(&hu)) {
		record(http.StatusTooManyRequests, "concurrency_limit", "对方并发会话已达上限", "", nil)
		return
	}
	tr, err := s.rdResolveTransport(cu, ckey.DeviceID, &hu, req.HostDeviceID, req.InboundID)
	if err != nil {
		serverError(c, err)
		return
	}
	if tr == nil {
		record(http.StatusForbidden, "host_not_reachable", "目标设备不在可达范围内", "", nil)
		return
	}
	dev, err := s.rdDeviceRow(hu.ID, req.HostDeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	if dev == nil || !dev.AllowHost {
		record(http.StatusForbidden, "host_remote_off", "对方设备未开启允许被控", "", tr)
		return
	}
	mode := rdConsentMode(dev)
	// R2/R3 negotiation, settled before consent: the display pick
	// must name a display the host actually reported (a refusal
	// like any other pre-check, on the ledger via record below);
	// audio degrades silently to the capability bit.
	caps := rdHostCaps(dev)
	displayID, ok := rdNegotiateDisplay(caps, req.SelectedDisplayID)
	if !ok {
		record(http.StatusBadRequest, "invalid_display", "目标显示器不在被控端上报的显示器列表内", mode, tr)
		return
	}
	sess := &store.RDSession{
		ID:               store.NewID(),
		ControllerUserID: cu.ID, ControllerDeviceID: ckey.DeviceID,
		HostUserID: hu.ID, HostDeviceID: req.HostDeviceID,
		InboundID: tr.inbound.ID, ConsentMode: mode,
		DisplayID: displayID,
		CreatedAt: now, UpdatedAt: now,
	}
	sess.AudioEnabled = req.AudioEnabled && caps != nil && caps.Audio
	if tr.kind == "ovpn" {
		sess.Path = "ovpn-relay"
	}
	switch mode {
	case rdConsentPassword:
		pwKey := rdPwKey(hu.ID, req.HostDeviceID)
		if s.rdPw().lockedOut(pwKey, now) {
			record(http.StatusTooManyRequests, "access_password_locked", "访问密码错误次数过多，已锁定一段时间", mode, tr)
			return
		}
		if req.AccessPassword == "" {
			record(http.StatusUnauthorized, "access_password_required", "该设备需要访问密码", mode, tr)
			return
		}
		if dev.AccessPassHash == "" || bcrypt.CompareHashAndPassword([]byte(dev.AccessPassHash), []byte(req.AccessPassword)) != nil {
			s.rdPw().fail(pwKey, now)
			record(http.StatusUnauthorized, "access_password_invalid", "访问密码不正确", mode, tr)
			return
		}
		s.rdPw().clear(pwKey)
		sess.Status, sess.Presented, sess.StartedAt = rdStatusAccepted, true, &now
	case rdConsentTempCode:
		if req.TempCode == "" {
			record(http.StatusUnauthorized, "temp_code_required", "该设备需要临时验证码", mode, tr)
			return
		}
		if dev.TempCodeHash == "" || dev.TempCodeExpiresAt == nil || now.After(*dev.TempCodeExpiresAt) ||
			hashToken(strings.TrimSpace(req.TempCode)) != dev.TempCodeHash {
			record(http.StatusUnauthorized, "temp_code_invalid", "临时验证码不正确或已过期", mode, tr)
			return
		}
		// Single use: a verified code is spent whether or not the
		// media ever comes up.
		_ = s.st.DB.Model(&store.RDDevice{}).
			Where("user_id = ? AND device_id = ?", hu.ID, req.HostDeviceID).
			Updates(map[string]any{"temp_code_hash": "", "temp_code_expires_at": nil}).Error
		sess.Status, sess.Presented, sess.StartedAt = rdStatusAccepted, true, &now
	default: // confirm
		sess.Status, sess.Presented = rdStatusPending, true
	}
	if err := s.st.DB.Create(sess).Error; err != nil {
		serverError(c, err)
		return
	}
	status := http.StatusOK
	view := s.rdSessionView(sess)
	view["expiresAt"] = sess.CreatedAt.Add(rdPendingTimeout)
	c.JSON(status, view)
}

// rdClientRespondSession is POST /wg-client/rd/sessions/:id/respond:
// the host's answer to a pending request (the confirm grade; the
// other grades are settled at initiation and never reach pending).
func (s *Server) rdClientRespondSession(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	sess := s.rdLoadSessionFor(c, u, key.DeviceID)
	if sess == nil {
		return
	}
	if sess.HostUserID != u.ID || sess.HostDeviceID != key.DeviceID {
		rdFail(c, http.StatusNotFound, "session_not_found", "会话不存在")
		return
	}
	var req struct {
		Accept bool `json:"accept"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	now := time.Now().UTC()
	s.rdConvergeSession(sess, now)
	switch sess.Status {
	case rdStatusTimeout:
		rdFail(c, http.StatusConflict, "session_timeout", "请求已超时自动拒绝")
		return
	case rdStatusPending:
		// proceed
	default:
		rdFail(c, http.StatusConflict, "session_not_pending", "会话已不在等待确认状态")
		return
	}
	if req.Accept {
		sess.Status, sess.StartedAt = rdStatusAccepted, &now
	} else {
		sess.Status, sess.Reason, sess.EndedAt = rdStatusRejected, "host_rejected", &now
	}
	sess.UpdatedAt = now
	if err := s.st.DB.Save(sess).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.rdSessionView(sess))
}

// rdClientEndSession is POST /wg-client/rd/sessions/:id/end:
// either party closes. A live session ends normally; the
// controller withdrawing a still-pending request terminates it;
// the host ending a pending request is a rejection.
func (s *Server) rdClientEndSession(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	sess := s.rdLoadSessionFor(c, u, key.DeviceID)
	if sess == nil {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)
	now := time.Now().UTC()
	s.rdConvergeSession(sess, now)
	isHost := sess.HostUserID == u.ID && sess.HostDeviceID == key.DeviceID
	switch sess.Status {
	case rdStatusAccepted:
		sess.Status, sess.EndedAt = rdStatusEnded, &now
		if r := strings.TrimSpace(req.Reason); r != "" && len([]rune(r)) <= 64 {
			sess.Reason = r
		}
	case rdStatusPending:
		if isHost {
			sess.Status, sess.Reason, sess.EndedAt = rdStatusRejected, "host_rejected", &now
		} else {
			sess.Status, sess.Reason, sess.EndedAt = rdStatusTerminated, "controller_cancelled", &now
		}
	default:
		rdFail(c, http.StatusConflict, "session_closed", "会话已经结束")
		return
	}
	sess.UpdatedAt = now
	if err := s.st.DB.Save(sess).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.rdSessionView(sess))
}

// rdClientReportSession is POST /wg-client/rd/sessions/:id/report:
// a party reports the carriage the media actually took (the panel
// cannot observe direct-vs-relay itself — the p2p state machine
// owns that decision client-side).
func (s *Server) rdClientReportSession(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	sess := s.rdLoadSessionFor(c, u, key.DeviceID)
	if sess == nil {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	now := time.Now().UTC()
	s.rdConvergeSession(sess, now)
	if sess.Status != rdStatusAccepted {
		rdFail(c, http.StatusConflict, "session_not_active", "会话不在进行中")
		return
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", sess.InboundID).Error; err != nil {
		serverError(c, err)
		return
	}
	valid := false
	switch in.Core {
	case model.CoreWireGuard:
		valid = req.Path == "wg-direct" || req.Path == "wg-relay"
	case model.CoreOpenVPN:
		valid = req.Path == "ovpn-relay"
	}
	if !valid {
		badRequest(c, fmt.Errorf("路径 %q 与会话承载不符", req.Path))
		return
	}
	sess.Path, sess.UpdatedAt = req.Path, now
	if err := s.st.DB.Save(sess).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.rdSessionView(sess))
}

// --- Connect by device ID ----------------------------------------------

// rdResolveDeviceOwner finds every account that owns a device
// with this ID, across the three device-identity sources. Device
// IDs are minted unique per user (see newWGDeviceID), so more
// than one owner means the bare ID is ambiguous.
func (s *Server) rdResolveDeviceOwner(deviceID string) ([]string, error) {
	seen := map[string]bool{}
	var owners []string
	add := func(uid string) {
		if uid != "" && !seen[uid] {
			seen[uid] = true
			owners = append(owners, uid)
		}
	}
	var keys []store.UserWGKey
	if err := s.st.DB.Where("device_id = ?", deviceID).Find(&keys).Error; err != nil {
		return nil, err
	}
	for _, k := range keys {
		add(k.UserID)
	}
	var devs []store.RDDevice
	if err := s.st.DB.Where("device_id = ?", deviceID).Find(&devs).Error; err != nil {
		return nil, err
	}
	for _, d := range devs {
		add(d.UserID)
	}
	var certs []store.UserOVPNCert
	if err := s.st.DB.Where("device_id = ?", deviceID).Find(&certs).Error; err != nil {
		return nil, err
	}
	for _, ct := range certs {
		add(ct.UserID)
	}
	return owners, nil
}

// rdClientConnectByID is POST /wg-client/rd/connect: initiate a
// session naming only the host's device ID (the ToDesk shape).
// The panel resolves the owner, then every gate of the named
// flow applies unchanged.
func (s *Server) rdClientConnectByID(c *gin.Context) {
	_, cu, ckey := s.wgClientAuth(c)
	if cu == nil {
		return
	}
	if ckey.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	var req struct {
		DeviceID          string `json:"deviceId"`
		AccessPassword    string `json:"accessPassword"`
		TempCode          string `json:"tempCode"`
		SelectedDisplayID string `json:"selectedDisplayId"`
		AudioEnabled      bool   `json:"audioEnabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if req.DeviceID == "" {
		rdFail(c, http.StatusNotFound, "host_not_found", "目标设备不存在")
		return
	}
	owners, err := s.rdResolveDeviceOwner(req.DeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	if len(owners) == 0 {
		rdFail(c, http.StatusNotFound, "host_not_found", "目标设备不存在")
		return
	}
	if len(owners) > 1 {
		rdFail(c, http.StatusConflict, "ambiguous_device", "该设备 ID 对应多台设备，请从设备列表中选择")
		return
	}
	var hu store.User
	if err := s.st.DB.First(&hu, "id = ?", owners[0]).Error; err != nil {
		rdFail(c, http.StatusNotFound, "host_not_found", "目标设备不存在")
		return
	}
	s.rdCreateSessionWith(c, cu, ckey, hu, rdCreateReq{
		HostUserID: hu.ID, HostDeviceID: req.DeviceID,
		AccessPassword: req.AccessPassword, TempCode: req.TempCode,
		SelectedDisplayID: req.SelectedDisplayID, AudioEnabled: req.AudioEnabled,
	})
}

// --- Host discovery ----------------------------------------------------

// rdClientHosts is GET /wg-client/rd/hosts: the hosts this
// controller may ask to control (design §10 step 3) — only devices
// that declared allow-host, whose owners are entitled, and that
// this device can actually reach on some carriage. Anything else
// is not listed at all.
func (s *Server) rdClientHosts(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	now := time.Now().UTC()
	out := make([]gin.H, 0)
	// Presence: a host counts as online when its device token was
	// used recently. Client daemons poll the panel continuously
	// (peer sync + RD inbox), and wgClientAuth touches last_used_at
	// at most once per 5 minutes, so a 10-minute window reads as
	// "alive" without flapping. The client's RDHost contract has
	// always carried this field; the panel simply never sent it,
	// so every host decoded as offline.
	active := map[string]bool{}
	var toks []store.WGDeviceToken
	_ = s.st.DB.Where("revoked_at IS NULL AND last_used_at IS NOT NULL AND last_used_at > ?",
		now.Add(-10*time.Minute)).Find(&toks).Error
	for _, t := range toks {
		active[t.UserID+"|"+t.DeviceID] = true
	}
	if rdAccountOK(u) && userRDAllowed(u, now) {
		var devs []store.RDDevice
		s.st.DB.Where("allow_host = ?", true).Order("user_id, device_id").Limit(500).Find(&devs)
		for _, d := range devs {
			if d.UserID == u.ID && d.DeviceID == key.DeviceID {
				continue
			}
			var hu store.User
			if err := s.st.DB.First(&hu, "id = ?", d.UserID).Error; err != nil {
				continue
			}
			if !rdAccountOK(&hu) || !userRDAllowed(&hu, now) {
				continue
			}
			tr, err := s.rdResolveTransport(u, key.DeviceID, &hu, d.DeviceID, "")
			if err != nil {
				serverError(c, err)
				return
			}
			if tr == nil {
				continue
			}
			out = append(out, gin.H{
				"userId": hu.ID, "username": hu.Username,
				"deviceId": d.DeviceID, "deviceName": s.rdDeviceName(hu.ID, d.DeviceID),
				"inboundId": tr.inbound.ID, "inboundTag": tr.inbound.Tag,
				"transport": tr.kind, "consentMode": rdConsentMode(&d),
				"online":       active[hu.ID+"|"+d.DeviceID],
				"capabilities": rdCapsView(&d),
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"hosts": out})
}

// --- Inbox (long-poll event feed) -------------------------------------

// rdInboxSnapshot builds the device's current event list and the
// version stamp over it. Events: a session_request for every
// pending session addressed to this host device, and a
// session_update for every terminal or live outcome the device is
// a party to — except pre-check rejections, which never reached
// the host and are delivered only to their controller (who already
// got the refusal synchronously). Terminal history is bounded to
// the last day; live rows always ride.
func (s *Server) rdInboxSnapshot(userID, deviceID string) ([]gin.H, string) {
	var rows []store.RDSession
	s.st.DB.Where("(host_user_id = ? AND host_device_id = ?) OR (controller_user_id = ? AND controller_device_id = ?)",
		userID, deviceID, userID, deviceID).
		Order("created_at DESC").Limit(200).Find(&rows)
	views := s.rdSessionViews(rows)
	events := make([]gin.H, 0, len(rows))
	var parts []string
	for i, r := range rows {
		isHost := r.HostUserID == userID && r.HostDeviceID == deviceID
		var typ string
		switch {
		case isHost && r.Status == rdStatusPending:
			typ = "session_request"
		case r.Status == rdStatusPending:
			continue // the controller's own pending request: it knows
		case isHost && !r.Presented:
			continue
		case r.Status != rdStatusAccepted && time.Since(r.UpdatedAt) > 24*time.Hour:
			continue
		default:
			typ = "session_update"
		}
		events = append(events, gin.H{"type": typ, "session": views[i]})
		parts = append(parts, r.ID+"="+r.Status+"@"+r.UpdatedAt.Format(time.RFC3339Nano))
	}
	// File transfers (R3) ride the same feed: a proposal, an
	// answer and a completion in any of these sessions are
	// transfer_update events, versioned like the sessions so a
	// transition wakes the peer's long-poll. Live transfers
	// always ride; terminal ones are bounded to the last day,
	// the session rule.
	if len(rows) > 0 {
		sids := make([]string, 0, len(rows))
		for _, r := range rows {
			sids = append(sids, r.ID)
		}
		var trs []store.RDFileTransfer
		s.st.DB.Where("session_id IN ?", sids).
			Order("created_at DESC").Limit(200).Find(&trs)
		for i := range trs {
			tr := &trs[i]
			live := tr.Status == rdTransferProposed || tr.Status == rdTransferAccepted
			if !live && time.Since(tr.UpdatedAt) > 24*time.Hour {
				continue
			}
			events = append(events, gin.H{"type": "transfer_update", "transfer": rdTransferView(tr)})
			parts = append(parts, "ft:"+tr.ID+"="+tr.Status+"@"+tr.UpdatedAt.Format(time.RFC3339Nano))
		}
	}
	return events, hashToken(strings.Join(parts, "|"))
}

// rdClientInbox is GET /wg-client/rd/inbox?since=&wait=: the
// session event feed, long-polled exactly like peer sync. A
// consent request, an outcome, or a panel-forced termination
// (surfaced by convergence at poll time) all change the version
// and wake the poll.
func (s *Server) rdClientInbox(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusOK, gin.H{"revoked": true, "events": []gin.H{}})
		return
	}
	since := c.Query("since")
	wait, _ := strconv.Atoi(c.Query("wait"))
	if wait < 0 {
		wait = 0
	}
	if wait > 25 {
		wait = 25
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		s.rdConvergeUserSessions(u.ID, time.Now().UTC())
		events, version := s.rdInboxSnapshot(u.ID, key.DeviceID)
		changed := version != since
		if !changed && wait > 0 && time.Now().Before(deadline) {
			select {
			case <-c.Request.Context().Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		c.JSON(http.StatusOK, gin.H{"changed": changed, "version": version, "events": events})
		return
	}
}

// --- Admin ledger -------------------------------------------------------

// listRDSessionsHandler is GET /rd-sessions: the admin read-only
// view of the session ledger (= the audit, design §10), with the
// shared q-less filter set (user / device / status) and the
// {items, total} pagination envelope. The management page is a
// later batch; the API is the R0 deliverable.
func (s *Server) listRDSessionsHandler(c *gin.Context) {
	s.rdConvergeLive(time.Now().UTC())
	q := s.st.DB.Model(&store.RDSession{})
	if v := c.Query("userId"); v != "" {
		q = q.Where("controller_user_id = ? OR host_user_id = ?", v, v)
	}
	if v := c.Query("deviceId"); v != "" {
		q = q.Where("controller_device_id = ? OR host_device_id = ?", v, v)
	}
	if v := c.Query("status"); v != "" {
		q = q.Where("status = ?", v)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		serverError(c, err)
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	var rows []store.RDSession
	if err := q.Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&rows).Error; err != nil {
		serverError(c, err)
		return
	}
	views := s.rdSessionViews(rows)
	items := make([]gin.H, 0, len(views))
	items = append(items, views...)
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}
