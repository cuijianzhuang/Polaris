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
}

// setOVPNSessions replaces one node's rich rows for a user.
func (s *Server) setOVPNSessions(userID, nodeID string, rows []ovpnRichSession, now time.Time) {
	s.ovpnSessMu.Lock()
	defer s.ovpnSessMu.Unlock()
	if s.ovpnSess == nil {
		s.ovpnSess = map[string]map[string][]ovpnRichSession{}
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
