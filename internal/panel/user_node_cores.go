package panel

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Core management for user-owned nodes. An owner node starts with only
// the Xray skeleton core, so protocols only another core supports
// (Hysteria2 on sing-box, …) could never be created on it: assignCore
// picks among installed cores and installs none. Owners may therefore
// install and remove cores on their own approved nodes — but only the
// proxy cores. The infrastructure cores stay admin-only: forwarder and
// gost are relay engines, caddy and cloudflared front the operator's
// CDN profiles.
var ownerCoreTypes = map[model.CoreType]bool{
	model.CoreXray: true, model.CoreSingbox: true,
	model.CoreMihomo: true, model.CoreHysteria: true,
}

type ownedCoreReq struct {
	Type      model.CoreType `json:"type" binding:"required"`
	Version   string         `json:"version"` // empty = the panel's default version
	IsDefault bool           `json:"isDefault"`
}

// installOwnedCore is the shared install flow for an owner's core: the
// portal's POST and the panel member's POST run the same allowlist, the
// same version defaulting and the same setCoreVersion core the admin
// API uses. Failures are answered here; ok=false means the response is
// already written.
func (s *Server) installOwnedCore(c *gin.Context, actor string, n *store.Node, req ownedCoreReq) (*store.Core, bool) {
	if !ownerCoreTypes[req.Type] {
		badRequest(c, errors.New("该内核不开放给自带节点（可用：xray、singbox、mihomo、hysteria）"))
		return nil, false
	}
	version := req.Version
	if version == "" {
		version = s.defaultCoreVersion(c.Request.Context(), req.Type)
	}
	cur, code, err := s.setCoreVersion(n.ID, req.Type, version, req.IsDefault)
	if err != nil {
		c.JSON(code, gin.H{"error": err.Error()})
		return nil, false
	}
	s.audit(actor, "core.install", n.DisplayName, fmt.Sprintf("%s %s", req.Type, version), clientIP(c.Request))
	return cur, true
}

// deleteOwnedCore removes a core from an owner's node, under the same
// guards the admin delete runs (a core carrying inbounds, or one holding
// up a managed CDN tunnel, stays). Failures are answered here.
func (s *Server) deleteOwnedCore(c *gin.Context, actor string, n *store.Node, coreID string) bool {
	var cur store.Core
	if err := s.st.DB.First(&cur, "id = ? AND node_id = ?", coreID, n.ID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "内核不存在"})
		return false
	}
	var cnt int64
	if cur.Type == model.CoreCloudflared {
		if err := s.st.DB.Model(&store.CDNProfile{}).Where("tunnel_node_id = ? AND tunnel_managed = ?", cur.NodeID, true).Count(&cnt).Error; err != nil {
			dbError(c, err)
			return false
		}
		if cnt > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "请先在 CDN 配置档停用 Agent 托管隧道"})
			return false
		}
	}
	s.st.DB.Model(&store.Inbound{}).Where("node_id = ? AND core = ?", cur.NodeID, cur.Type).Count(&cnt)
	if cnt > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("该内核仍承载 %d 个入站，请先删除这些入站", cnt)})
		return false
	}
	if err := s.st.DB.Delete(&cur).Error; err != nil {
		dbError(c, err)
		return false
	}
	s.MarkDirty("core removed", cur.NodeID)
	s.audit(actor, "core.delete", n.DisplayName, string(cur.Type), clientIP(c.Request))
	return true
}

// portalApprovedNodeForCores is portalApprovedNode with the wording for
// core management (a pending node's cores are frozen for the same reason
// its inbounds are: nothing is served until approval).
func (s *Server) portalApprovedNodeForCores(c *gin.Context, u *store.User) *store.Node {
	n := s.portalOwnedNode(c, u)
	if n == nil {
		return nil
	}
	switch n.ReviewState {
	case "approved":
		return n
	case "pending":
		c.JSON(http.StatusForbidden, gin.H{"error": "节点待管理员审批，通过后才能管理内核"})
	default:
		c.JSON(http.StatusForbidden, gin.H{"error": "节点已被管理员拒绝，无法管理内核，请删除后重新添加"})
	}
	return nil
}

// portalInstallNodeCore is POST /u/my-nodes/:id/cores.
func (s *Server) portalInstallNodeCore(c *gin.Context) {
	if !portalWrite(c) {
		return
	}
	u := s.portalNodeUser(c)
	if u == nil {
		return
	}
	n := s.portalApprovedNodeForCores(c, u)
	if n == nil {
		return
	}
	var req ownedCoreReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	cur, ok := s.installOwnedCore(c, s.portalActorFor(c, u), n, req)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, cur)
}

// portalDeleteNodeCore is DELETE /u/my-nodes/:id/cores/:coreId.
func (s *Server) portalDeleteNodeCore(c *gin.Context) {
	if !portalWrite(c) {
		return
	}
	u := s.portalNodeUser(c)
	if u == nil {
		return
	}
	n := s.portalApprovedNodeForCores(c, u)
	if n == nil {
		return
	}
	if !s.deleteOwnedCore(c, s.portalActorFor(c, u), n, c.Param("coreId")) {
		return
	}
	c.Status(http.StatusNoContent)
}
