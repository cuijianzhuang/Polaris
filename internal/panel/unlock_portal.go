package panel

import (
	"net"
	"net/http"

	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// Portal (member) side of the external unlock service: a user
// authorizes their current public IP on a public backend and then
// points their devices' DNS at it — the classic DNS-unlock model.
// Authorization is per (user, backend); the IP joins the backend's
// allow-list on its next spec push.

const maxUnlockBackendsPerUser = 5

type portalUnlockBackend struct {
	NodeID   string `json:"nodeId"`
	Name     string `json:"name"`
	Region   string `json:"region"`
	Flag     string `json:"flag"`
	Endpoint string `json:"endpoint"`
	DNSPort  int    `json:"dnsPort"`
	MyIP     string `json:"myIp,omitempty"`
}

func (s *Server) portalUnlockState(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请重新登录"})
		return
	}
	out := gin.H{"enabled": false, "backends": []portalUnlockBackend{}, "currentIp": clientIP(c.Request)}
	if !s.unlockPublicEnabled() {
		c.JSON(http.StatusOK, out)
		return
	}
	out["enabled"] = true
	mine := map[string]string{}
	var myRows []store.UnlockClient
	s.st.DB.Where("user_id = ?", u.ID).Find(&myRows)
	for _, r := range myRows {
		mine[r.BackendNodeID] = r.IP
	}
	var rows []store.NodeUnlock
	s.st.DB.Where("backend_enabled = ? AND public_service = ?", true, true).Find(&rows)
	backends := []portalUnlockBackend{}
	for _, r := range rows {
		var n store.Node
		if err := s.st.DB.First(&n, "id = ?", r.NodeID).Error; err != nil {
			continue
		}
		ips := s.nodeKnownIPs(r.NodeID)
		if len(ips) == 0 {
			continue
		}
		port := r.DNSPort
		if port <= 0 {
			port = 53
		}
		backends = append(backends, portalUnlockBackend{
			NodeID:   r.NodeID,
			Name:     n.Name,
			Region:   n.Region,
			Flag:     n.Flag,
			Endpoint: ips[0],
			DNSPort:  port,
			MyIP:     mine[r.NodeID],
		})
	}
	out["backends"] = backends
	c.JSON(http.StatusOK, out)
}

type portalUnlockReq struct {
	Backend string `json:"backend"`
}

func (s *Server) portalUnlockAuthorize(c *gin.Context) {
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请重新登录"})
		return
	}
	if !s.unlockPublicEnabled() {
		c.JSON(http.StatusForbidden, gin.H{"error": "解锁服务未开放"})
		return
	}
	var req portalUnlockReq
	if err := c.ShouldBindJSON(&req); err != nil || req.Backend == "" {
		badRequest(c, err)
		return
	}
	row := s.nodeUnlockRow(req.Backend)
	if row == nil || !row.BackendEnabled || !row.PublicService {
		c.JSON(http.StatusNotFound, gin.H{"error": "该解锁服务不存在"})
		return
	}
	ip := clientIP(c.Request)
	if net.ParseIP(ip) == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无法识别当前 IP"})
		return
	}
	var count int64
	s.st.DB.Model(&store.UnlockClient{}).Where("user_id = ? AND backend_node_id <> ?", u.ID, req.Backend).Count(&count)
	var existing store.UnlockClient
	isNew := s.st.DB.First(&existing, "user_id = ? AND backend_node_id = ?", u.ID, req.Backend).Error != nil
	if isNew && count >= maxUnlockBackendsPerUser {
		c.JSON(http.StatusBadRequest, gin.H{"error": "最多授权 5 个解锁服务"})
		return
	}
	cl := store.UnlockClient{UserID: u.ID, BackendNodeID: req.Backend, IP: ip}
	if err := s.st.DB.Save(&cl).Error; err != nil {
		dbError(c, err)
		return
	}
	s.MarkDirty("unlock client authorized", req.Backend)
	c.JSON(http.StatusOK, gin.H{"ip": ip})
}

func (s *Server) portalUnlockRevoke(c *gin.Context) {
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请重新登录"})
		return
	}
	var req portalUnlockReq
	if err := c.ShouldBindJSON(&req); err != nil || req.Backend == "" {
		badRequest(c, err)
		return
	}
	s.st.DB.Where("user_id = ? AND backend_node_id = ?", u.ID, req.Backend).Delete(&store.UnlockClient{})
	s.MarkDirty("unlock client revoked", req.Backend)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
