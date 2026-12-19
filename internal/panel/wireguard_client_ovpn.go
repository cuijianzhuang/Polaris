package panel

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN mesh nodes for the self-built client: the mesh page
// lists every inbound-created node the user is entitled to —
// WireGuard via /wg-client/inbounds, OpenVPN via the two
// endpoints here — and lets the user freely pick which to use.
// Profile issuance reuses the portal machinery (entitlement,
// certificate auto-issue, one assembly path), so the file the
// client receives is byte-identical to the portal download.

// wgClientOVPNInbounds is GET /wg-client/ovpn-inbounds.
func (s *Server) wgClientOVPNInbounds(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusOK, gin.H{"revoked": true, "inbounds": []gin.H{}})
		return
	}
	var ins []store.Inbound
	if err := s.st.DB.Where("enabled = ? AND core = ?", true, model.CoreOpenVPN).
		Order("port").Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	byInbound, err := s.inboundUsers(ids)
	if err != nil {
		serverError(c, err)
		return
	}
	cert, _ := s.activeOVPNCert(u.ID)
	out := make([]gin.H, 0, len(ins))
	for i := range ins {
		in := &ins[i]
		mine := false
		for _, x := range byInbound[in.ID] {
			if x.ID == u.ID {
				mine = true
				break
			}
		}
		if !mine {
			continue
		}
		var node store.Node
		if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
			continue
		}
		m := s.toModelInbound(in)
		transport := "udp"
		if m.Transport.Type == model.TransTCP {
			transport = "tcp"
		}
		out = append(out, gin.H{
			"inboundId":    in.ID,
			"tag":          in.Tag,
			"nodeName":     node.Name,
			"host":         nodeHost(&node),
			"port":         m.Port,
			"transport":    transport,
			"certpass":     m.Protocol.OVPNMode == "certpass",
			"totpRequired": m.Protocol.OVPNMode == "certpass" && m.Protocol.OVPNTOTPRequired,
			"hasCert":      cert != nil,
		})
	}
	c.JSON(http.StatusOK, gin.H{"inbounds": out})
}

// wgClientOVPNProfile is POST /wg-client/ovpn-profile
// {inboundId}: returns the assembled .ovpn for this device's
// user (certificate auto-issued on first use, same as the
// portal download).
func (s *Server) wgClientOVPNProfile(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "device_revoked", "code": "device_revoked"})
		return
	}
	var req struct {
		InboundID string `json:"inboundId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.InboundID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "inboundId required"})
		return
	}
	in, status, msg, err := s.resolveOVPNInbound(u, req.InboundID)
	if err != nil {
		serverError(c, err)
		return
	}
	if status != 0 {
		c.JSON(status, gin.H{"error": msg})
		return
	}
	cert, err := s.activeOVPNCert(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	if cert == nil {
		if cert, err = s.issueOVPNCert(u); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
		serverError(c, err)
		return
	}
	profile, err := s.assembleOVPN(u, in, &node, cert)
	if err != nil {
		serverError(c, err)
		return
	}
	s.audit(u.Username, "user.ovpn_profile_client", in.Tag, "自研客户端获取 OpenVPN 配置", clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"profile": profile, "fileName": ovpnFileName(in), "tag": in.Tag})
}
