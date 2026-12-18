package panel

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Remote desktop R2/R3 signalling (design docs/design/
// remote-desktop.md §12, batches R2/R3 — panel side only): the
// capability negotiation R0 deferred, multi-display selection and
// switching, and the file-transfer proposal ledger. The contract
// pinned here is the one the desktop client codes against:
//
//   - A host reports capabilities with its settings declaration
//     (displays, fileTransfer, audio). The panel stores the
//     latest report, shows it in the hosts list and in session
//     views, and validates against it. A host that never reported
//     is a v1 host: one implicit display, no file transfer, no
//     audio — requests degrade to that instead of erroring.
//   - A session starts on the controller's selectedDisplayId
//     when given (validated against the host's displays), else
//     on the host's primary display; the controller switches
//     mid-session through POST .../sessions/:id/display, and the
//     host learns the new pick from its inbox session_update —
//     the session view IS the switch signal. The ledger keeps
//     the current display and the switch count.
//   - File transfers are proposed / answered / completed over
//     the session (POST .../sessions/:id/transfers, then
//     .../transfers/:tid/respond|complete); the peer learns
//     every transition from transfer_update inbox events. Only
//     metadata ever reaches the panel (rd_file_transfers); the
//     bytes ride the session data channel.
//   - Audio is capability-bit only: negotiated at initiation
//     (asked AND reported) and remembered on the session row.
//
// Entitlement posture is unchanged: everything here rides a live
// R0 session or a device declaration, behind the same §10 checks.

// --- Capabilities ---------------------------------------------------

// rdHostCaps returns the host device's reported capabilities, or
// nil when the device never reported any (a v1 host).
func rdHostCaps(dev *store.RDDevice) *store.RDCapabilities {
	if dev == nil || !dev.CapsReported {
		return nil
	}
	caps := dev.Capabilities.V
	return &caps
}

// rdCapsView renders a device's capabilities for the wire: nil
// (JSON null) when never reported, else the report with the
// display list normalised to an array.
func rdCapsView(dev *store.RDDevice) any {
	caps := rdHostCaps(dev)
	if caps == nil {
		return nil
	}
	out := *caps
	if out.Displays == nil {
		out.Displays = []store.RDDisplay{}
	}
	return out
}

// validRDCapabilities bounds a capability report at declaration
// time: a sane display count, addressable display IDs, and
// dimensions a capture pipeline could plausibly produce.
func validRDCapabilities(caps *store.RDCapabilities) error {
	if len(caps.Displays) > 16 {
		return fmt.Errorf("显示器数量过多（%d）", len(caps.Displays))
	}
	seen := map[string]bool{}
	for _, d := range caps.Displays {
		if d.ID == "" || len(d.ID) > 64 {
			return fmt.Errorf("显示器 ID 不合法")
		}
		if seen[d.ID] {
			return fmt.Errorf("显示器 ID 重复：%s", d.ID)
		}
		seen[d.ID] = true
		if d.Width < 0 || d.Width > 16384 || d.Height < 0 || d.Height > 16384 {
			return fmt.Errorf("显示器 %s 的分辨率不合法", d.ID)
		}
	}
	return nil
}

// rdDefaultDisplay resolves the display a session starts on when
// the controller named none: the host's primary display, else its
// first, else "" (no displays reported — a v1 host).
func rdDefaultDisplay(caps *store.RDCapabilities) string {
	if caps == nil || len(caps.Displays) == 0 {
		return ""
	}
	for _, d := range caps.Displays {
		if d.Primary {
			return d.ID
		}
	}
	return caps.Displays[0].ID
}

// rdNegotiateDisplay validates the controller's display pick
// against the host's report: an empty pick takes the default; a
// named display must be one the host actually reported (a v1
// host, with no report, has no nameable displays at all).
func rdNegotiateDisplay(caps *store.RDCapabilities, selected string) (string, bool) {
	if selected == "" {
		return rdDefaultDisplay(caps), true
	}
	if caps != nil {
		for _, d := range caps.Displays {
			if d.ID == selected {
				return selected, true
			}
		}
	}
	return "", false
}

// --- Display switching (R2) -----------------------------------------

// rdClientSwitchDisplay is POST /wg-client/rd/sessions/:id/display:
// the controller moves a live session to another of the host's
// displays. The write lands on the session row, so the host's
// next inbox poll carries it as a session_update — no separate
// message channel is needed. Switching to the display already in
// use is a no-op and does not bump the switch count.
func (s *Server) rdClientSwitchDisplay(c *gin.Context) {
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
	if sess.ControllerUserID != u.ID || sess.ControllerDeviceID != key.DeviceID {
		rdFail(c, http.StatusNotFound, "session_not_found", "会话不存在")
		return
	}
	var req struct {
		DisplayID string `json:"displayId"`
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
	dev, err := s.rdDeviceRow(sess.HostUserID, sess.HostDeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	if _, ok := rdNegotiateDisplay(rdHostCaps(dev), req.DisplayID); !ok || req.DisplayID == "" {
		rdFail(c, http.StatusBadRequest, "invalid_display", "目标显示器不在被控端上报的显示器列表内")
		return
	}
	if req.DisplayID != sess.DisplayID {
		sess.DisplayID = req.DisplayID
		sess.DisplaySwitches++
		sess.UpdatedAt = now
		if err := s.st.DB.Save(sess).Error; err != nil {
			serverError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, s.rdSessionView(sess))
}

// --- File transfer (R3) -----------------------------------------------

// Transfer statuses (store.RDFileTransfer).
const (
	rdTransferProposed  = "proposed"
	rdTransferAccepted  = "accepted"
	rdTransferRejected  = "rejected"
	rdTransferCompleted = "completed"
	rdTransferFailed    = "failed"
)

// Transfer directions (store.RDFileTransfer.Direction): where the
// file lands. The proposer is always the sender, so to_host is
// the controller's to propose and to_controller the host's.
const (
	rdDirectionToHost       = "to_host"
	rdDirectionToController = "to_controller"
)

// defaultRDFileTransferMaxBytes is the per-file proposal cap when
// the rd_file_transfer_max_bytes setting is unset or invalid:
// 2 GiB — large enough for the "grab a log bundle / installer off
// the other machine" reality, small enough that an accidental
// propose of a disk image is refused instead of staged.
const defaultRDFileTransferMaxBytes = int64(2) << 30

// rdFileTransferMaxBytes resolves the proposal size cap from the
// panel setting rd_file_transfer_max_bytes (bytes; a positive
// integer overrides the default).
func (s *Server) rdFileTransferMaxBytes() int64 {
	v := strings.TrimSpace(s.st.GetSetting("rd_file_transfer_max_bytes", ""))
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		return n
	}
	return defaultRDFileTransferMaxBytes
}

// rdTransferView renders one transfer row.
func rdTransferView(t *store.RDFileTransfer) gin.H {
	return gin.H{
		"id": t.ID, "sessionId": t.SessionID,
		"fromUserId": t.FromUserID, "fromDeviceId": t.FromDeviceID,
		"toUserId": t.ToUserID, "toDeviceId": t.ToDeviceID,
		"direction": t.Direction, "fileName": t.FileName,
		"size": t.Size, "sha256": t.SHA256,
		"status": t.Status, "reason": t.Reason,
		"bytesTransferred": t.BytesTransferred,
		"createdAt":        t.CreatedAt, "endedAt": t.EndedAt,
	}
}

func rdTransferViews(rows []store.RDFileTransfer) []gin.H {
	out := make([]gin.H, 0, len(rows))
	for i := range rows {
		out = append(out, rdTransferView(&rows[i]))
	}
	return out
}

// rdLoadTransferFor loads one transfer and checks the caller is
// one of its two parties (as the exact device); anything else is
// the same 404 as a nonexistent transfer (the session posture).
func (s *Server) rdLoadTransferFor(c *gin.Context, u *store.User, deviceID string) *store.RDFileTransfer {
	var tr store.RDFileTransfer
	if err := s.st.DB.First(&tr, "id = ?", c.Param("tid")).Error; err != nil {
		rdFail(c, http.StatusNotFound, "transfer_not_found", "文件传输不存在")
		return nil
	}
	party := (tr.FromUserID == u.ID && tr.FromDeviceID == deviceID) ||
		(tr.ToUserID == u.ID && tr.ToDeviceID == deviceID)
	if !party {
		rdFail(c, http.StatusNotFound, "transfer_not_found", "文件传输不存在")
		return nil
	}
	return &tr
}

func validSHA256Hex(v string) bool {
	if len(v) != 64 {
		return false
	}
	for _, r := range v {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// rdClientProposeTransfer is POST /wg-client/rd/sessions/:id/transfers:
// a party proposes sending one file to the other side of a live
// session. Field-shape problems answer without a row; the panel's
// own refusals (host without the capability, size over the cap)
// are written as rejected rows before answering, so they audit
// like any other transfer.
func (s *Server) rdClientProposeTransfer(c *gin.Context) {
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
		FileName  string `json:"fileName"`
		Size      *int64 `json:"size"`
		SHA256    string `json:"sha256"`
		Direction string `json:"direction"`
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
	isHost := sess.HostUserID == u.ID && sess.HostDeviceID == key.DeviceID
	name := strings.TrimSpace(req.FileName)
	switch {
	case name == "" || len([]rune(name)) > 255 || strings.ContainsAny(name, "/\\\x00"):
		badRequest(c, fmt.Errorf("文件名不合法"))
		return
	case req.Size == nil || *req.Size < 0:
		badRequest(c, fmt.Errorf("文件大小不合法"))
		return
	case !validSHA256Hex(strings.ToLower(req.SHA256)):
		badRequest(c, fmt.Errorf("sha256 需为 64 位十六进制"))
		return
	case req.Direction != rdDirectionToHost && req.Direction != rdDirectionToController:
		rdFail(c, http.StatusBadRequest, "invalid_direction", "传输方向不合法")
		return
	case req.Direction == rdDirectionToHost && isHost:
		rdFail(c, http.StatusBadRequest, "invalid_direction", "to_host 方向只能由主控端提议")
		return
	case req.Direction == rdDirectionToController && !isHost:
		rdFail(c, http.StatusBadRequest, "invalid_direction", "to_controller 方向只能由被控端提议")
		return
	}
	tr := &store.RDFileTransfer{
		ID:        store.NewID(),
		SessionID: sess.ID,
		Direction: req.Direction, FileName: name,
		Size: *req.Size, SHA256: strings.ToLower(req.SHA256),
		CreatedAt: now, UpdatedAt: now,
	}
	if isHost {
		tr.FromUserID, tr.FromDeviceID = sess.HostUserID, sess.HostDeviceID
		tr.ToUserID, tr.ToDeviceID = sess.ControllerUserID, sess.ControllerDeviceID
	} else {
		tr.FromUserID, tr.FromDeviceID = sess.ControllerUserID, sess.ControllerDeviceID
		tr.ToUserID, tr.ToDeviceID = sess.HostUserID, sess.HostDeviceID
	}
	// refuse records the panel's own refusal as a rejected row
	// and answers it — the refusal is part of the audit trail.
	refuse := func(status int, code, msg string) {
		tr.Status, tr.Reason, tr.EndedAt = rdTransferRejected, code, &now
		_ = s.st.DB.Create(tr).Error
		rdFail(c, status, code, msg)
	}
	dev, err := s.rdDeviceRow(sess.HostUserID, sess.HostDeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	if caps := rdHostCaps(dev); caps == nil || !caps.FileTransfer {
		refuse(http.StatusForbidden, "file_transfer_unsupported", "被控端未上报文件传输能力")
		return
	}
	if max := s.rdFileTransferMaxBytes(); tr.Size > max {
		refuse(http.StatusRequestEntityTooLarge, "file_too_large",
			fmt.Sprintf("文件超过单文件上限 %d 字节", max))
		return
	}
	tr.Status = rdTransferProposed
	if err := s.st.DB.Create(tr).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, rdTransferView(tr))
}

// rdClientRespondTransfer is POST /wg-client/rd/transfers/:tid/respond:
// the receiving party answers a proposal. Only the receiver may
// answer — the proposer (or anyone else) gets the not-found
// posture, mirroring the session respond endpoint's role check.
func (s *Server) rdClientRespondTransfer(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	tr := s.rdLoadTransferFor(c, u, key.DeviceID)
	if tr == nil {
		return
	}
	if tr.ToUserID != u.ID || tr.ToDeviceID != key.DeviceID {
		rdFail(c, http.StatusNotFound, "transfer_not_found", "文件传输不存在")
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
	if tr.Status != rdTransferProposed {
		rdFail(c, http.StatusConflict, "transfer_closed", "传输已不在待确认状态")
		return
	}
	if req.Accept {
		tr.Status = rdTransferAccepted
	} else {
		tr.Status, tr.Reason, tr.EndedAt = rdTransferRejected, "receiver_rejected", &now
	}
	tr.UpdatedAt = now
	if err := s.st.DB.Save(tr).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, rdTransferView(tr))
}

// rdClientCompleteTransfer is POST /wg-client/rd/transfers/:tid/complete:
// a party reports the outcome of an accepted transfer. The byte
// count is whatever the report claims — the panel never sees the
// data channel, so the report is the record (§10 audit posture).
// The first terminal report wins.
func (s *Server) rdClientCompleteTransfer(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		rdFail(c, http.StatusForbidden, "device_revoked", "设备已被吊销")
		return
	}
	tr := s.rdLoadTransferFor(c, u, key.DeviceID)
	if tr == nil {
		return
	}
	var req struct {
		Success          bool   `json:"success"`
		BytesTransferred *int64 `json:"bytesTransferred"`
		Reason           string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if req.BytesTransferred != nil && *req.BytesTransferred < 0 {
		badRequest(c, fmt.Errorf("已传字节数不合法"))
		return
	}
	now := time.Now().UTC()
	switch tr.Status {
	case rdTransferAccepted:
		// proceed
	case rdTransferProposed:
		rdFail(c, http.StatusConflict, "transfer_not_accepted", "传输尚未被接受")
		return
	default:
		rdFail(c, http.StatusConflict, "transfer_closed", "传输已经结束")
		return
	}
	if req.Success {
		tr.Status = rdTransferCompleted
		tr.BytesTransferred = tr.Size
		if req.BytesTransferred != nil {
			tr.BytesTransferred = *req.BytesTransferred
		}
	} else {
		tr.Status = rdTransferFailed
		if req.BytesTransferred != nil {
			tr.BytesTransferred = *req.BytesTransferred
		}
		if r := strings.TrimSpace(req.Reason); r != "" && len([]rune(r)) <= 255 {
			tr.Reason = r
		}
	}
	tr.EndedAt, tr.UpdatedAt = &now, now
	if err := s.st.DB.Save(tr).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, rdTransferView(tr))
}

// rdClientListTransfers is GET /wg-client/rd/sessions/:id/transfers:
// the session's transfer ledger for either party (the inbox is
// the push channel; this is the catch-up read behind it).
func (s *Server) rdClientListTransfers(c *gin.Context) {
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
	var rows []store.RDFileTransfer
	if err := s.st.DB.Where("session_id = ?", sess.ID).
		Order("created_at ASC, id ASC").Limit(500).Find(&rows).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"transfers": rdTransferViews(rows)})
}
