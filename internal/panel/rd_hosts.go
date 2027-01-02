package panel

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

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
