package panel

import (
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Per-device WireGuard subnet announcements (design wireguard-mesh
// §4.2, batch 3): a device may announce LAN subnets behind it into
// the mesh. The config lives on the WGStaticIP row for the
// user × device × inbound (see store), is validated here on write,
// and reaches the node through spec builds (model.User.WGSubnets)
// and client configs (the mesh-mode AllowedIPs set) — both already
// consume the column; this file is the write surface batch 1 left
// out: the admin API below and the portal endpoint in
// portal_vpn_wg.go.

// prepareWGPolicy validates the graded group rules of a WireGuard
// inbound at save time (called from prepareInbound): every member
// of every group must be an existing panel user. The rule set's
// internal consistency (names, partition, allow pairs) is model
// validation's job; existence needs the store, the same split
// prepareOVPNPolicy uses for OpenVPN group names.
func (s *Server) prepareWGPolicy(m *model.Inbound) error {
	if m.Protocol.WGGroupRules == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, g := range m.Protocol.WGGroupRules.Groups {
		for _, id := range g.Members {
			if seen[id] {
				continue
			}
			seen[id] = true
			var n int64
			if err := s.st.DB.Model(&store.User{}).Where("id = ?", id).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("WireGuard 分组 %q 引用了不存在的用户 %q", g.Name, id)
			}
		}
	}
	return nil
}

// validateWGClientNet checks one device's announced subnets for
// one WireGuard inbound. The rules are OpenVPN's, shared verbatim:
// validateOVPNClientNet already enforces CIDR syntax, no duplicate
// or mutually overlapping announcements, no overlap with the
// inbound's address pool, and no overlap with the subnets other
// devices announce on the same inbound (push routes / DNS are a
// per-user OpenVPN push concept and stay empty here).
func validateWGClientNet(poolCIDR string, subnets, otherSubnets []string) error {
	return validateOVPNClientNet(poolCIDR, subnets, nil, nil, otherSubnets)
}

// wgOtherSubnets collects every announced subnet on the inbound
// except the (user, device) row being written — other users' rows
// AND this user's other devices' rows, since two devices claiming
// the same LAN would make the server's peer routing just as
// ambiguous as two users would (the OVPN per-device widening).
func (s *Server) wgOtherSubnets(inboundID, userID, deviceID string) ([]string, error) {
	var rows []store.WGStaticIP
	if err := s.st.DB.Where("inbound_id = ? AND NOT (user_id = ? AND device_id = ?)", inboundID, userID, deviceID).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	var others []string
	for _, r := range rows {
		others = append(others, wgSubnetList(r)...)
	}
	return others, nil
}

// saveWGClientNet validates and persists one device's announced
// subnets on one inbound, creating the config-only WGStaticIP row
// when the device has none yet (wgStaticIPFor fills its address in
// place at the next spec build). The caller owns auditing and
// MarkDirty; both write paths (admin API, portal self-service)
// share this so the validation can never drift between them.
func (s *Server) saveWGClientNet(u *store.User, in *store.Inbound, deviceID string, subnets []string) error {
	others, err := s.wgOtherSubnets(in.ID, u.ID, deviceID)
	if err != nil {
		return err
	}
	if err := validateWGClientNet(in.Protocol.V.VPNPoolV4, subnets, others); err != nil {
		return err
	}
	var row store.WGStaticIP
	if err := s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?", u.ID, deviceID, in.ID).Error; err != nil {
		row = store.WGStaticIP{UserID: u.ID, DeviceID: deviceID, InboundID: in.ID, CreatedAt: time.Now()}
		if err := s.st.DB.Create(&row).Error; err != nil {
			return err
		}
	}
	// A keyed update, not Save: the row's DeviceID may be "" (the
	// default device), and GORM's Save treats a composite key with
	// a zero component as unset and inserts, colliding with the
	// very row being updated (the OVPN twin's lesson).
	return s.st.DB.Model(&store.WGStaticIP{}).
		Where("user_id = ? AND device_id = ? AND inbound_id = ?", u.ID, deviceID, in.ID).
		Update("subnets", ovpnMarshalList(subnets)).Error
}

// wgClientNetView is one user × device × inbound announcement row
// as the admin API exposes it (the OVPNClientNetView twin, minus
// the push options WireGuard does not have).
type wgClientNetView struct {
	InboundID  string   `json:"inboundId"`
	InboundTag string   `json:"inboundTag"`
	NodeID     string   `json:"nodeId"`
	DeviceID   string   `json:"deviceId"`
	StaticIP   string   `json:"staticIp,omitempty"`
	Subnets    []string `json:"subnets"`
}

func (s *Server) wgClientNetViews(userID string) ([]wgClientNetView, error) {
	var rows []store.WGStaticIP
	if err := s.st.DB.Where("user_id = ?", userID).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []wgClientNetView{}
	for _, r := range rows {
		subnets := wgSubnetList(r)
		if r.IP == "" && len(subnets) == 0 {
			continue
		}
		v := wgClientNetView{InboundID: r.InboundID, DeviceID: r.DeviceID, StaticIP: r.IP, Subnets: subnets}
		var in store.Inbound
		if err := s.st.DB.First(&in, "id = ?", r.InboundID).Error; err == nil {
			v.InboundTag, v.NodeID = in.Tag, in.NodeID
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) getWGClientNetHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	views, err := s.wgClientNetViews(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"wgClientNet": views})
}

func (s *Server) putWGClientNetHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var req struct {
		InboundID string   `json:"inboundId"`
		DeviceID  string   `json:"deviceId"`
		Subnets   []string `json:"subnets"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if v := c.Query("deviceId"); v != "" {
		req.DeviceID = v
	}
	if req.DeviceID != "" && !ovpnDeviceIDRe.MatchString(req.DeviceID) {
		badRequest(c, fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", req.DeviceID))
		return
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", req.InboundID).Error; err != nil {
		dbError(c, err)
		return
	}
	if in.Core != model.CoreWireGuard {
		badRequest(c, fmt.Errorf("入站 %s 不是 WireGuard 入站", in.Tag))
		return
	}
	if err := s.saveWGClientNet(&u, &in, req.DeviceID, req.Subnets); err != nil {
		badRequest(c, err)
		return
	}
	s.MarkDirty("wireguard client net", in.NodeID)
	s.auditCtx(c, "user.wg_client_net", u.Username, "入站 "+in.Tag)
	views, err := s.wgClientNetViews(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"wgClientNet": views})
}
