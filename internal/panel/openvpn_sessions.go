package panel

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Rich OpenVPN sessions (module-page batch B): agents whose openvpn
// adapter speaks management status attach per-connection rows
// (CN / real address / byte counters / connect time) to the existing
// OnlineIPs report. The panel keeps the latest rows per (user, node)
// and the sessions endpoint joins them onto the IP-derived session
// list; agents that report IPs only keep working, their rows simply
// carry no rich fields.

type ovpnRichSession struct {
	InboundID      string
	CN             string
	VirtualIP      string
	RealAddr       string
	BytesIn        uint64
	BytesOut       uint64
	ConnectedSince time.Time // zero when the daemon stamp did not parse
	LastSeen       time.Time
	// UpBps / DownBps are the session's live rates, derived in
	// setOVPNSessions from the counter delta between successive
	// agent reports of the same connection (same virtual IP and
	// connect stamp). Rated is false until a second report of the
	// connection has been seen; the page then shows "—" rather than
	// a made-up zero.
	UpBps   float64
	DownBps float64
	Rated   bool
}

// setOVPNSessions replaces one node's rich rows for a user. Rows for
// a connection already present in the previous report gain live
// rates from the counter delta over the elapsed wall time; a report
// arriving too soon after the previous one (duplicate / retry)
// carries the previous rates over instead of spiking on a tiny
// interval, and a counter that went backwards (daemon restarted
// under the same connect stamp) reads as zero rather than a
// wrapped-around huge rate.
func (s *Server) setOVPNSessions(userID, nodeID string, rows []ovpnRichSession, now time.Time) {
	s.ovpnSessMu.Lock()
	defer s.ovpnSessMu.Unlock()
	if s.ovpnSess == nil {
		s.ovpnSess = map[string]map[string][]ovpnRichSession{}
	}
	type connKey struct {
		ip    string
		since int64
	}
	prev := map[connKey]ovpnRichSession{}
	for _, r := range s.ovpnSess[userID][nodeID] {
		prev[connKey{r.VirtualIP, r.ConnectedSince.Unix()}] = r
	}
	for i := range rows {
		old, ok := prev[connKey{rows[i].VirtualIP, rows[i].ConnectedSince.Unix()}]
		if !ok {
			continue
		}
		dt := now.Sub(old.LastSeen).Seconds()
		if dt < 5 {
			rows[i].UpBps, rows[i].DownBps, rows[i].Rated = old.UpBps, old.DownBps, old.Rated
			continue
		}
		rows[i].Rated = true
		if rows[i].BytesIn >= old.BytesIn {
			rows[i].UpBps = float64(rows[i].BytesIn-old.BytesIn) / dt
		}
		if rows[i].BytesOut >= old.BytesOut {
			rows[i].DownBps = float64(rows[i].BytesOut-old.BytesOut) / dt
		}
	}
	byNode := s.ovpnSess[userID]
	if byNode == nil {
		byNode = map[string][]ovpnRichSession{}
		s.ovpnSess[userID] = byNode
	}
	if len(rows) == 0 {
		delete(byNode, nodeID)
	} else {
		byNode[nodeID] = rows
	}
	if len(byNode) == 0 {
		delete(s.ovpnSess, userID)
	}
}

// ovpnRichFor returns the fresh rich row for (user, node, virtualIP),
// or nil when the reporting agent sent none (old agent) or it aged
// out with the online-IP window.
func (s *Server) ovpnRichFor(userID, nodeID, virtualIP string, now time.Time) *ovpnRichSession {
	s.ovpnSessMu.Lock()
	defer s.ovpnSessMu.Unlock()
	for _, r := range s.ovpnSess[userID][nodeID] {
		if r.VirtualIP == virtualIP && now.Sub(r.LastSeen) < onlineIPWindow {
			row := r
			return &row
		}
	}
	return nil
}

// --- Session device attribution (device-dimension batch 3) ---

// ovpnSessionDevice is the device a live session is attributed to.
// DeviceID "" is the user's default device; DeviceName is the
// certificate row's display name ("" for the default device and for
// a named device nobody named).
type ovpnSessionDevice struct {
	DeviceID   string
	DeviceName string
}

// ovpnStaticIPKey indexes pinned static addresses: a session whose
// only identity is its virtual IP may be attributed to a device
// ONLY when that IP is exactly the address pinned to the device on
// that inbound — never by guessing from the user alone.
type ovpnStaticIPKey struct {
	UserID    string
	InboundID string
	IP        string
}

// attributeOVPNSessionDevice resolves one session row's device
// (design openvpn-devices §6, batch 3). Pure: all inputs are
// pre-built tables, so the rules are unit-testable without a DB.
//
//   - Rich row (cn != ""): the CN is looked up in the live
//     certificate table (activeOVPNCNs — exact match, never string
//     splitting). A CN that resolves to a DIFFERENT user, or to no
//     live certificate at all (e.g. a revoked device's lingering
//     session), is an unknown identity: no attribution, and no
//     fallback to the static-IP rule — the daemon told us the CN,
//     and it is not a live device.
//   - IP-only row (old agent, cn == ""): attributed only when the
//     virtual IP equals a device's pinned static IP for this user
//     on this inbound; the device name is then taken from that
//     device's live certificate when one exists.
func attributeOVPNSessionDevice(cn, userID, inboundID, virtualIP string, cnMap map[string]ovpnCNRef, staticDeviceByIP map[ovpnStaticIPKey]string) (ovpnSessionDevice, bool) {
	if cn != "" {
		ref, ok := cnMap[cn]
		if !ok || ref.Cert == nil || ref.UserID != userID {
			return ovpnSessionDevice{}, false
		}
		return ovpnSessionDevice{DeviceID: ref.Cert.DeviceID, DeviceName: ref.Cert.DeviceName}, true
	}
	deviceID, ok := staticDeviceByIP[ovpnStaticIPKey{UserID: userID, InboundID: inboundID, IP: virtualIP}]
	if !ok {
		return ovpnSessionDevice{}, false
	}
	dev := ovpnSessionDevice{DeviceID: deviceID}
	for _, ref := range cnMap {
		if ref.Cert != nil && ref.UserID == userID && ref.Cert.DeviceID == deviceID {
			dev.DeviceName = ref.Cert.DeviceName
			break
		}
	}
	return dev, true
}

// killOVPNSessionHandler disconnects exactly one live OpenVPN
// session: POST /openvpn/sessions/kill {nodeId, inboundId, cn}. The
// command rides the existing panel->agent command channel to the
// node's openvpn adapter, which kills by common name on the one
// daemon instance serving that inbound. A session that no longer
// exists is an error (404), never a silent success. Admin-only: the
// route is in neither the operator nor the member whitelist.
func (s *Server) killOVPNSessionHandler(c *gin.Context) {
	var req struct {
		NodeID    string `json:"nodeId"`
		InboundID string `json:"inboundId"`
		CN        string `json:"cn"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	req.CN = strings.TrimSpace(req.CN)
	if req.NodeID == "" || req.InboundID == "" || req.CN == "" {
		badRequest(c, fmt.Errorf("nodeId、inboundId 与 cn 均为必填"))
		return
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", req.InboundID).Error; err != nil {
		dbError(c, err)
		return
	}
	if in.Core != model.CoreOpenVPN {
		badRequest(c, fmt.Errorf("入站 %s 不是 OpenVPN 入站", in.Tag))
		return
	}
	if in.NodeID != req.NodeID {
		badRequest(c, fmt.Errorf("入站 %s 不在节点 %s 上", in.Tag, req.NodeID))
		return
	}
	res, err := s.hub.Command(c.Request.Context(), req.NodeID, "ovpn_kill_session",
		map[string]string{"inbound_id": req.InboundID, "cn": req.CN}, 15*time.Second)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "节点离线或未响应，断开命令未送达：" + err.Error()})
		return
	}
	if !res.Ok {
		if strings.Contains(res.Error, "not found") {
			c.JSON(http.StatusNotFound, gin.H{"error": "会话已不存在（用户可能已断开）：" + res.Error})
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"error": res.Error})
		return
	}
	s.auditCtx(c, "openvpn.session_kill", in.Tag, fmt.Sprintf("node=%s cn=%s", req.NodeID, req.CN))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
