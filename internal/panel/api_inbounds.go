package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/core/singbox"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/panel/cdnkit"
	"github.com/cuijianzhuang/polaris/internal/panel/tpldiff"
	"github.com/cuijianzhuang/polaris/internal/store"
)

type inboundReq struct {
	OutboundIPStrategy *model.OutboundIPStrategy `json:"outboundIPStrategy,omitempty"`
	NodeID             string                    `json:"nodeId" binding:"required"`
	Core               model.CoreType            `json:"core"`
	Tag                string                    `json:"tag" binding:"required"`
	Listen             string                    `json:"listen"`
	Port               int                       `json:"port" binding:"required"`
	Protocol           model.ProtocolSpec        `json:"protocol"`
	Transport          model.TransportSpec       `json:"transport"`
	Security           model.SecuritySpec        `json:"security"`
	Sniffing           model.SniffSpec           `json:"sniffing"`
	Extra              json.RawMessage           `json:"extra"`
	Enabled            *bool                     `json:"enabled"`
	MuxGroupID         string                    `json:"muxGroupId,omitempty"`
	RelayOnly          *bool                     `json:"relayOnly,omitempty"`
	RelayAccess        *store.RelayAccessPolicy  `json:"relayAccess,omitempty"`
	Remark             string                    `json:"remark"`
	GroupIDs           []string                  `json:"groupIds"`
	// OutboundTag sends all traffic of the inbound to this egress ("" = routing rules decide).
	OutboundTag string `json:"outboundTag"`
	// SpeedLimitMbps caps the port's bandwidth on the node (0 = none).
	SpeedLimitMbps int `json:"speedLimitMbps"`
	// Create only: also publish through this CDN profile; CDNOnly drops
	// the direct entry so the node's address stays out of subscriptions.
	CDNProfileID string `json:"cdnProfileId,omitempty"`
	CDNOnly      bool   `json:"cdnOnly,omitempty"`
}

// inboundMeta is what an inbound row carries besides the model.
type inboundMeta struct {
	Remark         string
	OutboundTag    string
	SpeedLimitMbps int
	RelayOnly      bool
	RelayAccess    store.RelayAccessPolicy
	CDNProfileID   string
	CDNOnly        bool
}

func (r *inboundReq) meta() inboundMeta {
	m := inboundMeta{Remark: r.Remark, OutboundTag: r.OutboundTag, SpeedLimitMbps: r.SpeedLimitMbps, RelayOnly: r.RelayOnly != nil && *r.RelayOnly,
		CDNProfileID: r.CDNProfileID, CDNOnly: r.CDNOnly && r.CDNProfileID != ""}
	if r.RelayAccess != nil {
		m.RelayAccess = *r.RelayAccess
	}
	return m
}

func checkSpeedLimit(mbps int) error {
	if mbps < 0 || mbps > 100000 {
		return fmt.Errorf("限速应在 0–100000 Mbps 之间（0 为不限速）")
	}
	return nil
}

type inboundView struct {
	store.Inbound
	NodeName  string               `json:"nodeName"`
	UserCount int                  `json:"userCount"`
	GroupIDs  []string             `json:"groupIds"`
	Endpoints int64                `json:"endpoints"`
	Network   string               `json:"network"`
	CDN       bool                 `json:"cdnCapable"`
	Health    *store.InboundHealth `json:"health,omitempty"`
}

func (s *Server) inboundView(in store.Inbound, nodes map[string]string, users map[string][]store.User) inboundView {
	m := s.toModelInbound(&in)
	v := inboundView{Inbound: in, NodeName: nodes[in.NodeID], UserCount: len(users[in.ID]), Network: m.Network(), CDN: m.CDNCapable()}
	v.Security.V.RealityPublicKey = m.Security.RealityPublicKey
	v.Security.V.RealityPrivateKey = ""
	v.Protocol.V.ServerKey, v.Protocol.V.Decryption = "", ""
	v.Protocol.V.VPNPSK = ""             // write-only, like the other inbound secrets
	v.Protocol.V.OVPNTLSServerKey = ""   // panel-generated, never leaves the server
	v.Protocol.V.WGServerPrivateKey = "" // panel-generated; the public half stays visible
	v.Security.V.RealityMldsa65Seed = ""
	s.st.DB.Model(&store.GroupInbound{}).Where("inbound_id = ?", in.ID).Pluck("group_id", &v.GroupIDs)
	if v.GroupIDs == nil {
		v.GroupIDs = []string{}
	}
	s.st.DB.Model(&store.Endpoint{}).Where("inbound_id = ?", in.ID).Count(&v.Endpoints)
	var h store.InboundHealth
	if !in.RelayOnly && !isLoopbackHost(in.Listen) && s.st.DB.First(&h, "inbound_id = ?", in.ID).Error == nil {
		v.Health = &h
	}
	return v
}

func (s *Server) nodeNames() map[string]string {
	var ns []store.Node
	s.st.DB.Select("id", "name").Find(&ns)
	m := map[string]string{}
	for _, n := range ns {
		m[n.ID] = n.Name
	}
	return m
}

func (s *Server) listInbounds(c *gin.Context) {
	if u := memberUserOf(c); u != nil {
		s.memberListInbounds(c, u)
		return
	}
	q := s.st.DB.Order("node_id, port")
	if v := c.Query("node"); v != "" {
		q = q.Where("node_id = ?", v)
	}
	if v := c.Query("core"); v != "" {
		q = q.Where("core = ?", v)
	}
	if v := c.Query("template"); v != "" {
		q = q.Where("template_id = ?", v)
	}
	var ins []store.Inbound
	if err := q.Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	ids := make([]string, len(ins))
	for i, in := range ins {
		ids[i] = in.ID
	}
	users, _ := s.inboundUsers(ids)
	names := s.nodeNames()
	out := make([]inboundView, 0, len(ins))
	for _, in := range ins {
		out = append(out, s.inboundView(in, names, users))
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) getInbound(c *gin.Context) {
	if u := memberUserOf(c); u != nil {
		s.memberGetInbound(c, u)
		return
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	users, _ := s.inboundUsers([]string{in.ID})
	c.JSON(http.StatusOK, s.inboundView(in, s.nodeNames(), users))
}

// validateInbound runs preparation, certificate selection, core assignment and
// conflict checks; it is shared by the API and template engine.
func (s *Server) validateInbound(node *store.Node, m *model.Inbound, excludeID string) error {
	if err := s.prepareInbound(m); err != nil {
		return err
	}
	if excludeID != "" {
		if _, err := s.inboundTunnel(m, excludeID); err != nil {
			return err
		}
	}
	if err := s.ensureCert(node, m); err != nil {
		return err
	}
	if err := s.assignCore(node, m); err != nil {
		return err
	}
	// sing-box removed PROXY protocol in 1.6.0; a raw Extra with that key
	// aborts the core at startup. Reject it for sing-box landings at save time.
	if m.Core == model.CoreSingbox {
		if err := singbox.CheckInboundExtra(m.Extra); err != nil {
			return err
		}
	}
	if err := s.checkInboundOutboundIP(node, m); err != nil {
		return err
	}
	if err := s.validateFallbacks(m, excludeID); err != nil {
		return err
	}
	if err := s.validateMuxMember(node, m, excludeID); err != nil {
		return err
	}
	return s.portConflict(node.ID, m, excludeID)
}

func (r *inboundReq) toModel() model.Inbound {
	en := true
	if r.Enabled != nil {
		en = *r.Enabled
	}
	return model.Inbound{NodeID: r.NodeID, Core: r.Core, Tag: r.Tag, Listen: r.Listen, Port: r.Port, Protocol: r.Protocol,
		Transport: r.Transport, Security: r.Security, Sniffing: r.Sniffing, Extra: r.Extra, Enabled: en, OutboundIPStrategy: r.ipStrategy(),
		MuxGroupID: r.MuxGroupID}
}

func (r *inboundReq) ipStrategy() model.OutboundIPStrategy {
	if r.OutboundIPStrategy != nil {
		return *r.OutboundIPStrategy
	}
	return model.OutboundIPAuto
}

func fromModel(m *model.Inbound, row *store.Inbound) {
	row.OutboundIPStrategy = m.OutboundIPStrategy
	row.NodeID, row.Core, row.Tag, row.Listen, row.Port = m.NodeID, m.Core, m.Tag, m.Listen, m.Port
	row.Protocol, row.Transport = store.NewJSON(m.Protocol), store.NewJSON(m.Transport)
	row.Security, row.Sniffing = store.NewJSON(m.Security), store.NewJSON(m.Sniffing)
	row.Extra, row.Enabled = m.Extra, m.Enabled
	row.MuxGroupID = m.MuxGroupID
}

func (s *Server) createInbound(c *gin.Context) {
	if u := memberUserOf(c); u != nil {
		s.memberCreateInbound(c, u)
		return
	}
	var req inboundReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", req.NodeID).Error; err != nil {
		dbError(c, err)
		return
	}
	m := req.toModel()
	row, err := s.insertInbound(&node, &m, req.meta(), req.GroupIDs)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.MarkDirty("inbound "+row.Tag+" created", node.ID)
	s.autoSyncCDNProfile(req.CDNProfileID)
	s.auditCtx(c, "inbound.create", node.Name+"/"+row.Tag, fmt.Sprintf("%s %s+%s+%s :%d", row.Core, m.Protocol.Type, m.Transport.Type, m.Security.Type, m.Port))
	c.JSON(http.StatusCreated, gin.H{"inbound": row, "core": m.Core})
}

// insertInbound validates and stores a new inbound with its direct endpoint
// and group bindings (nil groups = the default groups).
func (s *Server) insertInbound(node *store.Node, m *model.Inbound, meta inboundMeta, groupIDs []string) (store.Inbound, error) {
	if meta.CDNProfileID != "" {
		var p store.CDNProfile
		if s.st.DB.First(&p, "id = ?", meta.CDNProfileID).Error == nil && cdnkit.Tunnel(&p) && !meta.CDNOnly {
			return store.Inbound{}, fmt.Errorf("Tunnel 入站必须选择只走 CDN，不能同时发布直连入口")
		}
	}
	if err := s.validateInbound(node, m, ""); err != nil {
		return store.Inbound{}, err
	}
	if m.MuxGroupID != "" && meta.RelayAccess.Enabled {
		return store.Inbound{}, fmt.Errorf("已启用中转来源限制的入站不能加入 SNI 复用组")
	}
	if m.MuxGroupID != "" && meta.CDNProfileID != "" {
		var p store.CDNProfile
		if s.st.DB.First(&p, "id = ?", meta.CDNProfileID).Error == nil && p.CaddyFronting {
			return store.Inbound{}, fmt.Errorf("入站已通过 Caddy 前置发布，不能同时加入 SNI 复用组")
		}
	}
	if err := s.checkOutboundTag(node.ID, meta.OutboundTag); err != nil {
		return store.Inbound{}, err
	}
	if err := checkSpeedLimit(meta.SpeedLimitMbps); err != nil {
		return store.Inbound{}, err
	}
	var taken int64
	s.st.DB.Model(&store.Inbound{}).Where("node_id = ? AND tag = ?", node.ID, m.Tag).Count(&taken)
	if taken > 0 {
		return store.Inbound{}, fmt.Errorf("节点 %s 上已有标签为 %s 的入站，请换一个标签", node.Name, m.Tag)
	}
	row := store.Inbound{ID: store.NewID(), Remark: meta.Remark, OutboundTag: meta.OutboundTag, SpeedLimitMbps: meta.SpeedLimitMbps, RelayOnly: meta.RelayOnly,
		OverriddenFields: store.NewJSON([]string{})}
	fromModel(m, &row)
	row.RelayAccess = store.NewJSON(meta.RelayAccess)
	if row.RelayAccess.V.Enabled {
		row.RelayOnly = true
	}
	if err := validateRelayAccessInbound(s.st.DB, row); err != nil {
		return store.Inbound{}, err
	}
	endpoints := []store.Endpoint{}
	if !meta.CDNOnly {
		endpoints = append(endpoints, store.Endpoint{ID: store.NewID(), InboundID: row.ID, Kind: "direct"})
	}
	if meta.CDNProfileID != "" {
		if err := s.checkCDNEndpoint(m, row.ID, row.RelayAccess.V.Enabled, meta.CDNProfileID, 0); err != nil {
			return store.Inbound{}, err
		}
		ep := store.Endpoint{ID: store.NewID(), InboundID: row.ID, Kind: "cdn", CDNProfileID: meta.CDNProfileID}
		assignCDNHost(s.st.DB, &ep, node.ID)
		endpoints = append(endpoints, ep)
	}
	s.sealInbound(&row)
	if node.OwnerID != "" {
		// An inbound on a user-owned node serves its owner alone (through
		// the owner's direct binding): it must never land in a group — not
		// via an explicit list from any caller, and not via the default
		// group fallback either.
		if len(groupIDs) > 0 {
			return store.Inbound{}, fmt.Errorf("用户自带节点的入站不能绑定分组")
		}
		groupIDs = []string{}
	}
	if groupIDs == nil {
		groupIDs = s.defaultGroupIDs() // looked up outside the transaction (single SQLite connection)
	}
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if meta.CDNProfileID != "" {
			if err := lockCDNReports(tx); err != nil {
				return err
			}
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		for i := range endpoints {
			if err := tx.Create(&endpoints[i]).Error; err != nil {
				return err
			}
		}
		if meta.CDNProfileID != "" {
			if err := validateAttachedTunnels(tx, row.ID); err != nil {
				return err
			}
		}
		for _, g := range groupIDs {
			if err := tx.Create(&store.GroupInbound{GroupID: g, InboundID: row.ID}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return row, err
}

func (s *Server) updateInbound(c *gin.Context) {
	if u := memberUserOf(c); u != nil {
		s.memberUpdateInbound(c, u)
		return
	}
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var req inboundReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	req.NodeID = row.NodeID // moving inbounds between nodes is not supported
	if req.RelayAccess != nil && templateHash(*req.RelayAccess) != templateHash(row.RelayAccess.V) {
		badRequest(c, fmt.Errorf("请使用 relay-access 接口修改访问保护"))
		return
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", row.NodeID).Error; err != nil {
		dbError(c, err)
		return
	}
	if node.OwnerID != "" && len(req.GroupIDs) > 0 {
		badRequest(c, fmt.Errorf("用户自带节点的入站不能绑定分组"))
		return
	}
	old := s.toModelInbound(&row)
	m := req.toModel()
	if req.OutboundIPStrategy == nil {
		m.OutboundIPStrategy = row.OutboundIPStrategy
	}
	if req.Enabled == nil {
		m.Enabled = row.Enabled
	}
	// Keep generated secrets unless explicitly replaced.
	if m.Security.Type == model.SecReality && m.Security.RealityPrivateKey == "" && old.Security.Type == model.SecReality {
		m.Security.RealityPrivateKey, m.Security.RealityPublicKey = old.Security.RealityPrivateKey, old.Security.RealityPublicKey
		if len(m.Security.RealityShortIDs) == 0 {
			m.Security.RealityShortIDs = old.Security.RealityShortIDs
		}
	}
	if m.Protocol.Type == model.ProtoShadowsocks && m.Protocol.ServerKey == "" && m.Protocol.Method == old.Protocol.Method {
		m.Protocol.ServerKey = old.Protocol.ServerKey
	}
	keepSecrets(&m, &old)
	if err := s.validateInbound(&node, &m, row.ID); err != nil {
		badRequest(c, err)
		return
	}
	if m.MuxGroupID != "" && row.RelayAccess.V.Enabled {
		badRequest(c, fmt.Errorf("已启用中转来源限制的入站不能加入 SNI 复用组"))
		return
	}
	if row.TemplateID != "" {
		row.OverriddenFields = store.NewJSON(mergeFields(row.OverriddenFields.V, diffFields(&old, &m)))
	}
	if err := s.checkOutboundTag(node.ID, req.OutboundTag); err != nil {
		badRequest(c, err)
		return
	}
	if err := checkSpeedLimit(req.SpeedLimitMbps); err != nil {
		badRequest(c, err)
		return
	}
	fromModel(&m, &row)
	if row.RelayAccess.V.Enabled && req.RelayOnly != nil && !*req.RelayOnly {
		badRequest(c, fmt.Errorf("来源限制开启时必须仅发布中转"))
		return
	}
	if err := validateRelayAccessInbound(s.st.DB, row); err != nil {
		badRequest(c, err)
		return
	}
	row.Remark, row.OutboundTag, row.SpeedLimitMbps = req.Remark, req.OutboundTag, req.SpeedLimitMbps
	s.sealInbound(&row)
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockCDNReports(tx); err != nil {
			return err
		}
		// Publication is edited independently; an older editor must not
		// overwrite a relay-only policy selected after it loaded this row.
		write := tx.Omit("RelayOnly", "RelayAccess", "OutboundIPStrategy")
		if req.RelayOnly != nil {
			row.RelayOnly = *req.RelayOnly
			write = tx.Omit("RelayAccess", "OutboundIPStrategy")
		}
		if err := write.Save(&row).Error; err != nil {
			return err
		}
		if err := validateAttachedTunnels(tx, row.ID); err != nil {
			return err
		}
		if req.OutboundIPStrategy != nil {
			if err := tx.Model(&store.Inbound{}).Where("id = ?", row.ID).Update("outbound_ip_strategy", row.OutboundIPStrategy).Error; err != nil {
				return err
			}
		}
		if req.GroupIDs != nil {
			if err := tx.Where("inbound_id = ?", row.ID).Delete(&store.GroupInbound{}).Error; err != nil {
				return err
			}
			for _, g := range req.GroupIDs {
				if err := tx.Create(&store.GroupInbound{GroupID: g, InboundID: row.ID}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		dbError(c, err)
		return
	}
	s.MarkDirty("inbound "+row.Tag+" updated", s.nodesForInbounds(row.ID)...)
	s.auditCtx(c, "inbound.update", node.Name+"/"+row.Tag, "")
	var current store.Inbound
	if s.st.DB.Select("relay_only").First(&current, "id = ?", row.ID).Error == nil {
		row.RelayOnly = current.RelayOnly
	}
	c.JSON(http.StatusOK, gin.H{"inbound": row, "core": m.Core})
}

func (s *Server) deleteInbound(c *gin.Context) {
	if u := memberUserOf(c); u != nil {
		s.memberDeleteInbound(c, u)
		return
	}
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var refs int64
	s.st.DB.Model(&store.Outbound{}).Where("node_ref_inbound_id = ?", row.ID).Count(&refs)
	if refs > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("有 %d 个出站 / 链路引用该入站，请先删除", refs)})
		return
	}
	if m := s.referencingMaster(row.ID); m != "" {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("入站「%s」把它作为回落目标，请先在该入站中移除", m)})
		return
	}
	nodes := s.nodesForInbounds(row.ID)
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		extra, e := s.cleanupManagedRelays(tx, row.ID, "")
		if e != nil {
			return e
		}
		nodes = append(nodes, extra...)

		tx.Where("inbound_id = ?", row.ID).Delete(&store.GroupInbound{})
		tx.Where("kind = ? AND target_id = ?", "inbound", row.ID).Delete(&store.UserAccess{})
		tx.Where("inbound_id = ?", row.ID).Delete(&store.Endpoint{})
		return tx.Delete(&row).Error
	})
	if err != nil {
		serverError(c, err)
		return
	}
	s.MarkDirty("inbound "+row.Tag+" deleted", nodes...)
	s.auditCtx(c, "inbound.delete", row.Tag, "")
	c.Status(http.StatusNoContent)
}

// previewInbound renders the native config of the inbound's core.
func (s *Server) previewInbound(c *gin.Context) {
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	spec, err := s.BuildSpec(row.NodeID)
	if err != nil {
		serverError(c, err)
		return
	}
	version := ""
	for _, cs := range spec.Cores {
		if cs.Type == row.Core {
			version = cs.Version
		}
	}
	ad, err := core.New(row.Core, core.Options{Version: version, Limit: outboundIPPreviewWire()})
	if err != nil {
		badRequest(c, err)
		return
	}
	cfg, err := ad.Render(spec)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"core": row.Core, "version": version, "config": string(cfg)})
}

// previewDraftInbound renders the native config as it would look with an
// unsaved inbound added (or replacing ?id=).
func (s *Server) previewDraftInbound(c *gin.Context) {
	var req inboundReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", req.NodeID).Error; err != nil {
		dbError(c, err)
		return
	}
	m := req.toModel()
	if m.Port == 0 {
		m.Port = 1
	}
	exclude := c.Query("id")
	if exclude != "" {
		var old store.Inbound
		if err := s.st.DB.First(&old, "id = ?", exclude).Error; err == nil {
			om := s.toModelInbound(&old)
			if m.Security.Type == model.SecReality && m.Security.RealityPrivateKey == "" {
				m.Security.RealityPrivateKey, m.Security.RealityPublicKey, m.Security.RealityShortIDs =
					om.Security.RealityPrivateKey, om.Security.RealityPublicKey, om.Security.RealityShortIDs
			}
			if m.Protocol.ServerKey == "" {
				m.Protocol.ServerKey = om.Protocol.ServerKey
			}
			keepSecrets(&m, &om)
		}
	}
	if err := s.validateInbound(&node, &m, exclude); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	spec, err := s.BuildSpec(node.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	if m.Security.CertificateID != "" {
		var cert store.Certificate
		if s.st.DB.First(&cert, "id = ?", m.Security.CertificateID).Error == nil {
			m.Security.CertPEM, m.Security.KeyPEM = cert.Cert, "<private key>"
		}
	}
	var ins []model.Inbound
	for _, x := range spec.Inbounds {
		if x.ID != exclude {
			ins = append(ins, x)
		}
	}
	spec.Inbounds = append(ins, m)
	version := ""
	for _, cs := range spec.Cores {
		if cs.Type == m.Core {
			version = cs.Version
		}
	}
	ad, err := core.New(m.Core, core.Options{Version: version, Limit: outboundIPPreviewWire()})
	if err != nil {
		badRequest(c, err)
		return
	}
	cfg, err := ad.Render(spec)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"core": m.Core, "version": version, "config": string(cfg)})
}

func (s *Server) listEndpoints(c *gin.Context) {
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var es []store.Endpoint
	s.st.DB.Where("inbound_id = ?", row.ID).Order("sort_order, created_at").Find(&es)
	c.JSON(http.StatusOK, s.endpointViews(&row, es))
}

func (s *Server) createEndpoint(c *gin.Context) {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var e store.Endpoint
	if err := c.ShouldBindJSON(&e); err != nil {
		badRequest(c, err)
		return
	}
	if e.Port < 0 || e.Port > 65535 {
		badRequest(c, fmt.Errorf("入口端口必须为 0（使用默认值）或 1–65535"))
		return
	}
	m := s.toModelInbound(&row)
	if tunnel, err := s.inboundTunnel(&m, row.ID); err != nil {
		badRequest(c, err)
		return
	} else if tunnel && (e.Kind != "cdn" || e.CDNProfileID == "") {
		badRequest(c, fmt.Errorf("Tunnel 入站不能添加直连或中转入口"))
		return
	}
	switch e.Kind {
	case "direct":
	case "cdn":
		if err := s.checkCDNEndpoint(&m, row.ID, row.RelayAccess.V.Enabled, e.CDNProfileID, e.Port); err != nil {
			badRequest(c, err)
			return
		}
		if row.MuxGroupID != "" {
			var p store.CDNProfile
			if s.st.DB.First(&p, "id = ?", e.CDNProfileID).Error == nil && p.CaddyFronting {
				badRequest(c, fmt.Errorf("SNI 复用组成员不能再通过 Caddy 前置发布"))
				return
			}
		}
	case "relay":
		var ch store.Chain
		if err := s.st.DB.First(&ch, "id = ?", e.RelayChainID).Error; err != nil {
			badRequest(c, fmt.Errorf("relay chain: %w", err))
			return
		}
		if ch.Mode != "l4" || len(ch.Hops.V) < 2 || ch.Hops.V[len(ch.Hops.V)-1].InboundID != row.ID || ch.Hops.V[len(ch.Hops.V)-1].NodeID != row.NodeID {
			badRequest(c, fmt.Errorf("该中转线路的落地与当前入站不匹配"))
			return
		}
		if ch.Disabled {
			badRequest(c, fmt.Errorf("该中转线路已停用，请先在中转管理中启用"))
			return
		}
	default:
		badRequest(c, fmt.Errorf("kind must be direct, cdn or relay"))
		return
	}
	e.ID, e.InboundID = store.NewID(), row.ID
	assignCDNHost(s.st.DB, &e, row.NodeID)
	if err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockCDNReports(tx); err != nil {
			return err
		}
		if err := tx.Create(&e).Error; err != nil {
			return err
		}
		return validateAttachedTunnels(tx, row.ID)
	}); err != nil {
		if _, ok := err.(cdnSchemeProblem); ok {
			badRequest(c, err)
			return
		}
		dbError(c, err)
		return
	}
	s.auditCtx(c, "endpoint.create", row.Tag, e.Kind)
	if e.Kind == "cdn" {
		// Caddy fronting is built from cdn entries.
		s.MarkDirty("cdn entry for "+row.Tag, row.NodeID)
		s.autoSyncCDNProfile(e.CDNProfileID)
	}
	c.JSON(http.StatusCreated, e)
}

func (s *Server) deleteEndpoint(c *gin.Context) {
	var endpoint store.Endpoint
	if err := s.st.DB.First(&endpoint, "id = ? AND inbound_id = ?", c.Param("eid"), c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	if endpoint.RelayChainID != "" {
		var chain store.Chain
		if s.st.DB.First(&chain, "id = ?", endpoint.RelayChainID).Error == nil && chain.Managed {
			c.JSON(http.StatusConflict, gin.H{"error": "该入口由一键中转管理，请停用或删除关联中转线路"})
			return
		}
	}

	deleted := false
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockCDNReports(tx); err != nil {
			return err
		}
		var p store.CDNProfile
		if endpoint.Kind == "cdn" {
			if err := tx.First(&p, "id = ?", endpoint.CDNProfileID).Error; err != nil && err != gorm.ErrRecordNotFound {
				return err
			}
		}
		res := tx.Where("id = ? AND inbound_id = ?", endpoint.ID, endpoint.InboundID).Delete(&store.Endpoint{})
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected > 0
		if deleted && cdnkit.Tunnel(&p) {
			var remaining int64
			if err := tx.Model(&store.Endpoint{}).Where("inbound_id = ?", endpoint.InboundID).Count(&remaining).Error; err != nil {
				return err
			}
			if remaining == 0 {
				return tx.Model(&store.Inbound{}).Where("id = ?", endpoint.InboundID).Update("enabled", false).Error
			}
		}
		return nil
	})
	if err != nil {
		dbError(c, err)
		return
	}
	if !deleted {
		notFound(c)
		return
	}
	if endpoint.Kind == "cdn" {
		s.MarkDirty("cdn entry removed", s.nodesForInbounds(endpoint.InboundID)...)
	}
	s.auditCtx(c, "endpoint.delete", c.Param("id"), c.Param("eid"))
	c.Status(http.StatusNoContent)
}

// diffFields lists top-level inbound fields that differ (for "overridden" tracking).
func diffFields(a, b *model.Inbound) []string {
	var out []string
	eq := func(x, y any) bool {
		bx, _ := json.Marshal(x)
		by, _ := json.Marshal(y)
		return string(bx) == string(by)
	}
	if a.OutboundIPStrategy != b.OutboundIPStrategy {
		out = append(out, "outboundIPStrategy")
	}
	if a.Port != b.Port {
		out = append(out, "port")
	}
	if a.Tag != b.Tag {
		out = append(out, "tag")
	}
	if !eq(a.Protocol, b.Protocol) {
		for _, change := range tpldiff.Changes("protocol", tpldiff.Object(a.Protocol), tpldiff.Object(b.Protocol)) {
			out = append(out, change.Field)
		}
	}
	if !eq(a.Transport, b.Transport) {
		for _, change := range tpldiff.Changes("transport", tpldiff.Object(a.Transport), tpldiff.Object(b.Transport)) {
			out = append(out, change.Field)
		}
	}
	sa, sb := a.Security, b.Security
	sa.CertPEM, sa.KeyPEM, sb.CertPEM, sb.KeyPEM = "", "", "", ""
	if !eq(sa, sb) {
		for _, change := range tpldiff.Changes("security", tpldiff.Object(sa), tpldiff.Object(sb)) {
			out = append(out, change.Field)
		}
	}
	if !eq(a.Sniffing, b.Sniffing) {
		for _, change := range tpldiff.Changes("sniffing", tpldiff.Object(a.Sniffing), tpldiff.Object(b.Sniffing)) {
			out = append(out, change.Field)
		}
	}
	if string(a.Extra) != string(b.Extra) {
		out = append(out, "extra")
	}
	return out
}

func mergeFields(a, b []string) []string {
	set := map[string]bool{}
	for _, x := range append(a, b...) {
		set[x] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkCDNEndpoint reports why the inbound cannot be published through the
// CDN profile (nil = it can).
func (s *Server) checkCDNEndpoint(m *model.Inbound, inboundID string, relayAccess bool, profileID string, port int) error {
	if !m.CDNCapable() {
		return fmt.Errorf("%s+%s 不能走 CDN（仅 WS / gRPC / HTTPUpgrade / XHTTP 且非 REALITY）", m.Transport.Type, m.Security.Type)
	}
	if profileID == "" {
		return fmt.Errorf("cdnProfileId is required")
	}
	var p store.CDNProfile
	if err := s.st.DB.First(&p, "id = ?", profileID).Error; err != nil {
		return fmt.Errorf("CDN 配置档不存在")
	}
	if relayAccess && p.CaddyFronting {
		return fmt.Errorf("来源限制不能与 Caddy 共用回源入口同时启用")
	}
	if problem := s.cdnEndpointProblem(m, inboundID, &p, port); problem != "" {
		return errors.New(problem)
	}
	if cdnkit.Tunnel(&p) {
		if relayAccess {
			return fmt.Errorf("Tunnel 回源不能同时启用中转来源限制")
		}
		if err := checkTunnelAttachments(s.st.DB, &p, inboundID, m.NodeID); err != nil {
			return err
		}
	}
	return nil
}
