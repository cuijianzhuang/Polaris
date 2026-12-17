package panel

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Per-user OpenVPN group networking (batch A1): a user may announce
// LAN subnets behind their client into the tunnel (ccd iroute) and
// carry extra per-user push options (routes / DNS). The config lives
// on the OVPNStaticIP row for the user × inbound (see store), is
// validated here on write, and reaches the daemon through spec
// builds (model.User.OVPN*).

// prepareOVPNPolicy validates the traffic-policy fields of an
// OpenVPN inbound at save time (called from prepareInbound): the
// DMZ user must exist (by VPN username, the identity CCD entries
// use) — its static-IP requirement is structural and checked by
// model validation — and every group named by a directional group
// rule must be an existing panel user group. OVPNDMZIP is
// spec-only material resolved during spec builds, so any value an
// admin payload carried is stripped here.
func (s *Server) prepareOVPNPolicy(m *model.Inbound) error {
	m.Protocol.OVPNDMZIP = ""
	if m.Protocol.OVPNDMZUser != "" {
		var n int64
		if err := s.st.DB.Model(&store.User{}).Where("vpn_username = ?", m.Protocol.OVPNDMZUser).Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("OpenVPN DMZ 用户 %q 不存在（按 VPN 用户名匹配）", m.Protocol.OVPNDMZUser)
		}
	}
	seen := map[string]bool{}
	for _, r := range m.Protocol.OVPNGroupRules {
		for _, name := range []string{r.From, r.To} {
			if seen[name] {
				continue
			}
			seen[name] = true
			var n int64
			if err := s.st.DB.Model(&store.Group{}).Where("name = ?", name).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("OpenVPN 组间规则引用了不存在的用户分组 %q", name)
			}
		}
	}
	return nil
}

// ovpnStringList decodes one JSON list column of an OVPNStaticIP row.
func ovpnStringList(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func ovpnNetLists(row store.OVPNStaticIP) (subnets, pushRoutes, pushDNS []string) {
	return ovpnStringList(row.Subnets), ovpnStringList(row.PushRoutes), ovpnStringList(row.PushDNS)
}

func ovpnMarshalList(list []string) string {
	if len(list) == 0 {
		return ""
	}
	b, _ := json.Marshal(list)
	return string(b)
}

// parseIPv4CIDRs validates a CIDR list and returns the parsed
// networks in input order. Only IPv4 is supported: the OpenVPN
// address pools and ccd rendering are IPv4-only.
func parseIPv4CIDRs(field string, list []string) ([]*net.IPNet, error) {
	out := make([]*net.IPNet, 0, len(list))
	for _, s := range list {
		_, rn, err := net.ParseCIDR(s)
		if err != nil || rn.IP.To4() == nil {
			return nil, fmt.Errorf("%s %q 不是合法的 IPv4 CIDR", field, s)
		}
		out = append(out, rn)
	}
	return out, nil
}

// cidrOverlap reports whether two CIDR blocks share any address.
// Both come from net.ParseCIDR (masked bases), so overlap is
// equivalent to one block containing the other's base.
func cidrOverlap(a, b *net.IPNet) bool {
	return a.Contains(b.IP) || b.Contains(a.IP)
}

// validateOVPNClientNet checks one user's group-networking config
// for one inbound: CIDR / IP syntax, no duplicate or mutually
// overlapping announced subnets, no overlap with the inbound's
// address pool, and no overlap with subnets other users announce on
// the same inbound (two clients claiming the same LAN would make
// the server's internal routing ambiguous). Push routes are only
// syntax-checked — pointing a route at an announced subnet is a
// legitimate use.
func validateOVPNClientNet(poolCIDR string, subnets, pushRoutes, pushDNS []string, otherSubnets []string) error {
	subs, err := parseIPv4CIDRs("子网宣告", subnets)
	if err != nil {
		return err
	}
	if _, err := parseIPv4CIDRs("推送路由", pushRoutes); err != nil {
		return err
	}
	for _, d := range pushDNS {
		if ip := net.ParseIP(d); ip == nil || ip.To4() == nil {
			return fmt.Errorf("推送 DNS %q 不是合法的 IPv4 地址", d)
		}
	}
	if poolCIDR != "" {
		if _, pool, err := net.ParseCIDR(poolCIDR); err == nil {
			for _, s := range subs {
				if cidrOverlap(s, pool) {
					return fmt.Errorf("子网宣告 %s 与入站地址池 %s 重叠", s.String(), poolCIDR)
				}
			}
		}
	}
	for i := range subs {
		for j := i + 1; j < len(subs); j++ {
			if cidrOverlap(subs[i], subs[j]) {
				return fmt.Errorf("子网宣告 %s 与 %s 互相重叠", subs[i].String(), subs[j].String())
			}
		}
	}
	others, err := parseIPv4CIDRs("子网宣告", otherSubnets)
	if err != nil {
		return err // a stored row is corrupt; surface it instead of writing over it
	}
	for _, s := range subs {
		for _, o := range others {
			if cidrOverlap(s, o) {
				return fmt.Errorf("子网宣告 %s 与其他用户已宣告的子网 %s 重叠", s.String(), o.String())
			}
		}
	}
	return nil
}

// ovpnClientNetView is one user × inbound config row as the admin
// API exposes it.
type ovpnClientNetView struct {
	InboundID  string   `json:"inboundId"`
	InboundTag string   `json:"inboundTag"`
	NodeID     string   `json:"nodeId"`
	DeviceID   string   `json:"deviceId"`
	StaticIP   string   `json:"staticIp,omitempty"`
	Subnets    []string `json:"subnets"`
	PushRoutes []string `json:"pushRoutes"`
	PushDNS    []string `json:"pushDns"`
}

func (s *Server) ovpnClientNetViews(userID string) ([]ovpnClientNetView, error) {
	var rows []store.OVPNStaticIP
	if err := s.st.DB.Where("user_id = ?", userID).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []ovpnClientNetView{}
	for _, r := range rows {
		subnets, pushRoutes, pushDNS := ovpnNetLists(r)
		if r.IP == "" && len(subnets) == 0 && len(pushRoutes) == 0 && len(pushDNS) == 0 {
			continue
		}
		v := ovpnClientNetView{InboundID: r.InboundID, DeviceID: r.DeviceID, StaticIP: r.IP,
			Subnets: subnets, PushRoutes: pushRoutes, PushDNS: pushDNS}
		var in store.Inbound
		if err := s.st.DB.First(&in, "id = ?", r.InboundID).Error; err == nil {
			v.InboundTag, v.NodeID = in.Tag, in.NodeID
		}
		if v.Subnets == nil {
			v.Subnets = []string{}
		}
		if v.PushRoutes == nil {
			v.PushRoutes = []string{}
		}
		if v.PushDNS == nil {
			v.PushDNS = []string{}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) getOVPNClientNetHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	views, err := s.ovpnClientNetViews(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ovpnClientNet": views})
}

func (s *Server) putOVPNClientNetHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var req struct {
		InboundID  string   `json:"inboundId"`
		DeviceID   string   `json:"deviceId"`
		Subnets    []string `json:"subnets"`
		PushRoutes []string `json:"pushRoutes"`
		PushDNS    []string `json:"pushDns"`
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
	if in.Core != model.CoreOpenVPN {
		badRequest(c, fmt.Errorf("入站 %s 不是 OpenVPN 入站", in.Tag))
		return
	}
	// Every OTHER row's announced subnets on this inbound: other
	// users' rows AND this user's other devices' rows. Two devices
	// of the same user announcing overlapping LANs would leave the
	// daemon's internal routing just as ambiguous as two users
	// would (design openvpn-devices §4, batch 1 widens the check
	// from per-user to per-device). Only the row being written —
	// (user, this device, inbound) — is excluded.
	var rows []store.OVPNStaticIP
	if err := s.st.DB.Where("inbound_id = ? AND NOT (user_id = ? AND device_id = ?)", in.ID, u.ID, req.DeviceID).Find(&rows).Error; err != nil {
		serverError(c, err)
		return
	}
	var others []string
	for _, r := range rows {
		subs, _, _ := ovpnNetLists(r)
		others = append(others, subs...)
	}
	pool := in.Protocol.V.VPNPoolV4
	if err := validateOVPNClientNet(pool, req.Subnets, req.PushRoutes, req.PushDNS, others); err != nil {
		badRequest(c, err)
		return
	}
	row := store.OVPNStaticIP{UserID: u.ID, DeviceID: req.DeviceID, InboundID: in.ID}
	if err := s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?", u.ID, req.DeviceID, in.ID).Error; err != nil {
		row = store.OVPNStaticIP{UserID: u.ID, DeviceID: req.DeviceID, InboundID: in.ID, CreatedAt: time.Now()}
		if err := s.st.DB.Create(&row).Error; err != nil {
			serverError(c, err)
			return
		}
	}
	// A keyed update, not Save: the row's DeviceID is "" (the
	// default device), and GORM's Save treats a composite key with
	// a zero component as unset and inserts, colliding with the
	// very row being updated.
	if err := s.st.DB.Model(&store.OVPNStaticIP{}).
		Where("user_id = ? AND device_id = ? AND inbound_id = ?", row.UserID, row.DeviceID, row.InboundID).
		Updates(map[string]any{
			"subnets":     ovpnMarshalList(req.Subnets),
			"push_routes": ovpnMarshalList(req.PushRoutes),
			"push_dns":    ovpnMarshalList(req.PushDNS),
		}).Error; err != nil {
		serverError(c, err)
		return
	}
	s.MarkDirty("openvpn client net", in.NodeID)
	s.auditCtx(c, "user.ovpn_client_net", u.Username, "入站 "+in.Tag)
	views, err := s.ovpnClientNetViews(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ovpnClientNet": views})
}
