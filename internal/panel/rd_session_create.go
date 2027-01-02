package panel

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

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
