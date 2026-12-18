package panel

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN module page data (admin console /openvpn): the certificate
// roster across all users. CA state and rotation stay on the existing
// /settings/vpn-ca endpoints; per-user issue / reissue / revoke stay
// on /users/:id/ovpn-cert. This endpoint only aggregates what the
// module page renders.

// certTimes extracts NotBefore / NotAfter from a PEM certificate,
// falling back to the row's issued / expiry stamps when the PEM does
// not parse.
func certTimes(row *store.UserOVPNCert) (time.Time, time.Time) {
	nb, na := row.IssuedAt, row.ExpiresAt
	if block, _ := pem.Decode([]byte(row.CertPEM)); block != nil {
		if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
			nb, na = cert.NotBefore, cert.NotAfter
		}
	}
	return nb, na
}

func ovpnCertStatus(row *store.UserOVPNCert, now time.Time) string {
	if row.RevokedAt != nil {
		return "revoked"
	}
	if !row.ExpiresAt.After(now) {
		return "expired"
	}
	return "active"
}

// listOVPNSessionsHandler returns the OpenVPN connections live right
// now. Sessions are derived from the agent online-IP reports held in
// shared state, where the openvpn adapter contributes tunnel
// addresses — a user reported on an inbound's node with an address
// inside the inbound's pool is connected to that inbound. Newer
// agents also attach the daemon's rich session rows to the same
// report (CN, real address, byte counters, connect time); those are
// joined onto the derived rows by (user, node, virtual IP). Agents
// that report IPs only keep their rows — the rich fields are simply
// absent, never a reason to drop the session. Each row is also
// attributed to a device (deviceId / deviceName) via
// attributeOVPNSessionDevice: rich rows by CN lookup in the live
// certificate table, IP-only rows only by an exact pinned-static-IP
// match; unattributed rows carry neither field.
func (s *Server) listOVPNSessionsHandler(c *gin.Context) {
	out, err := s.ovpnSessionRows()
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// ovpnSessionRows builds the live-session rows the handler serves;
// the /openvpn summary endpoint counts the same rows, so the strip's
// online-session number can never drift from the table below it.
func (s *Server) ovpnSessionRows() ([]gin.H, error) {
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreOpenVPN).Find(&ins).Error; err != nil {
		return nil, err
	}
	out := make([]gin.H, 0)
	if len(ins) == 0 {
		return out, nil
	}
	inIDs := make([]string, len(ins))
	for i, in := range ins {
		inIDs[i] = in.ID
	}
	byInbound, err := s.inboundUsers(inIDs)
	if err != nil {
		return nil, err
	}
	// Owner rows for everyone granted on any openvpn inbound.
	users := map[string]store.User{}
	{
		seen := map[string]bool{}
		var ids []string
		for _, us := range byInbound {
			for _, u := range us {
				if !seen[u.ID] {
					seen[u.ID] = true
					ids = append(ids, u.ID)
				}
			}
		}
		if len(ids) > 0 {
			var us []store.User
			if err := s.st.DB.Where("id IN ?", ids).Find(&us).Error; err != nil {
				return nil, err
			}
			for _, u := range us {
				users[u.ID] = u
			}
		}
	}
	nodeNames := map[string]string{}
	{
		var ns []store.Node
		s.st.DB.Select("id", "name").Find(&ns)
		for _, n := range ns {
			nodeNames[n.ID] = n.Name
		}
	}
	// Device attribution tables (batch 3): the live-certificate CN
	// map (the same table spec building uses — no second copy) and
	// the pinned static IPs, for IP-only rows from old agents.
	cnMap, err := s.activeOVPNCNs()
	if err != nil {
		return nil, err
	}
	staticDeviceByIP := map[ovpnStaticIPKey]string{}
	{
		var rows []store.OVPNStaticIP
		if err := s.st.DB.Where("inbound_id IN ? AND ip <> ''", inIDs).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			staticDeviceByIP[ovpnStaticIPKey{UserID: r.UserID, InboundID: r.InboundID, IP: r.IP}] = r.DeviceID
		}
	}
	ids := make([]string, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	snap := s.shared.onlineIPs(ids)
	now := time.Now()
	for i := range ins {
		in := &ins[i]
		m := s.toModelInbound(in)
		var pools []netip.Prefix
		for _, cidr := range []string{m.Protocol.VPNPoolV4, m.Protocol.VPNPoolV6} {
			if cidr == "" {
				continue
			}
			if p, err := netip.ParsePrefix(cidr); err == nil {
				pools = append(pools, p.Masked())
			}
		}
		if len(pools) == 0 {
			continue
		}
		for _, gu := range byInbound[in.ID] {
			u, ok := users[gu.ID]
			if !ok {
				continue
			}
			for raw, at := range snap[u.ID][in.NodeID] {
				if now.Sub(at) >= onlineIPWindow {
					continue
				}
				ip := normalizeOnlineIP(raw)
				if ip == "" {
					continue
				}
				addr, err := netip.ParseAddr(ip)
				if err != nil {
					continue
				}
				inPool := false
				for _, p := range pools {
					if p.Contains(addr) {
						inPool = true
						break
					}
				}
				if !inPool {
					continue
				}
				row := gin.H{
					"userId": u.ID, "username": u.Username, "email": u.Email,
					"vpnUsername": u.VPNUsername,
					"inboundId":   in.ID, "inboundTag": in.Tag,
					"nodeId": in.NodeID, "nodeName": nodeNames[in.NodeID],
					"virtualIp": ip, "lastSeen": at,
				}
				cn := ""
				if rich := s.ovpnRichFor(u.ID, in.NodeID, ip, now); rich != nil &&
					(rich.InboundID == "" || rich.InboundID == in.ID) {
					cn = rich.CN
					row["cn"] = rich.CN
					row["realAddr"] = rich.RealAddr
					// Byte counters are the daemon's per-connection
					// (per-CN, i.e. per-device) figures, passed through
					// row by row — never a per-user aggregate.
					row["bytesIn"] = rich.BytesIn
					row["bytesOut"] = rich.BytesOut
					if rich.Rated {
						row["upBps"] = int64(rich.UpBps)
						row["downBps"] = int64(rich.DownBps)
					}
					if !rich.ConnectedSince.IsZero() {
						row["connectedSince"] = rich.ConnectedSince
						row["durationSec"] = int64(now.Sub(rich.ConnectedSince).Seconds())
					}
				}
				// Device fields are set ONLY when attribution
				// succeeds: an unattributed row carries neither key,
				// which the page renders as "—". (The default device
				// attributes with deviceId "" present, so presence of
				// the key — not its value — is the signal.)
				if dev, ok := attributeOVPNSessionDevice(cn, u.ID, in.ID, ip, cnMap, staticDeviceByIP); ok {
					row["deviceId"] = dev.DeviceID
					row["deviceName"] = dev.DeviceName
				}
				out = append(out, row)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i]["inboundTag"].(string), out[j]["inboundTag"].(string); a != b {
			return a < b
		}
		if a, b := out[i]["username"].(string), out[j]["username"].(string); a != b {
			return a < b
		}
		return out[i]["virtualIp"].(string) < out[j]["virtualIp"].(string)
	})
	return out, nil
}

// batchOVPNCertsHandler applies one roster action (revoke or
// reissue) to many users in a single request, so the module page
// does not fan out into one HTTP call per selected certificate.
// Each user is processed independently: a failure for one (already
// revoked, no VPN username, unknown id) is reported in that user's
// result row and never aborts the rest of the batch. The response
// always carries one result per requested user id, in request order.
const ovpnBatchMaxUsers = 200

type ovpnBatchResult struct {
	UserID   string `json:"userId"`
	Username string `json:"username,omitempty"`
	OK       bool   `json:"ok"`
	Serial   string `json:"serial,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (s *Server) batchOVPNCertsHandler(c *gin.Context) {
	var req struct {
		Action  string   `json:"action"`
		UserIDs []string `json:"userIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if req.Action != "revoke" && req.Action != "reissue" {
		badRequest(c, fmt.Errorf("未知批量操作 %q，仅支持 revoke / reissue", req.Action))
		return
	}
	// Dedupe while keeping request order; an empty selection is a
	// client bug, not a no-op success.
	ids := make([]string, 0, len(req.UserIDs))
	seen := map[string]bool{}
	for _, id := range req.UserIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		badRequest(c, fmt.Errorf("未选择任何证书"))
		return
	}
	if len(ids) > ovpnBatchMaxUsers {
		badRequest(c, fmt.Errorf("单次批量操作最多 %d 张证书", ovpnBatchMaxUsers))
		return
	}
	results := make([]ovpnBatchResult, 0, len(ids))
	succeeded := 0
	for _, id := range ids {
		res := ovpnBatchResult{UserID: id}
		var u store.User
		if err := s.st.DB.First(&u, "id = ?", id).Error; err != nil {
			res.Error = "用户不存在"
			results = append(results, res)
			continue
		}
		res.Username = u.Username
		var row *store.UserOVPNCert
		var err error
		if req.Action == "revoke" {
			row, err = s.revokeOVPNCert(&u)
		} else {
			row, err = s.reissueOVPNCertFor(&u)
		}
		if err != nil {
			res.Error = err.Error()
		} else {
			res.OK = true
			res.Serial = row.Serial
			succeeded++
		}
		results = append(results, res)
	}
	action := "user.ovpn_cert_batch_revoke"
	if req.Action == "reissue" {
		action = "user.ovpn_cert_batch_reissue"
	}
	s.auditCtx(c, action, "openvpn-certs",
		fmt.Sprintf("共 %d 张，成功 %d，失败 %d", len(ids), succeeded, len(ids)-succeeded))
	c.JSON(http.StatusOK, gin.H{
		"results": results, "succeeded": succeeded, "failed": len(ids) - succeeded,
	})
}

// reissueOVPNCertFor reissues the user's DEFAULT-device
// certificate (revoke + fresh issue under the same DeviceID, the
// degrade-to-issue semantics of the single-certificate reissue
// handler). Batch callers act per user, i.e. on the default device.
func (s *Server) reissueOVPNCertFor(u *store.User) (*store.UserOVPNCert, error) {
	return s.reissueOVPNCertForDevice(u, "")
}

// listOVPNCertsHandler returns every issued OpenVPN client
// certificate joined with its owner, plus how many openvpn inbounds
// the owner is currently authorised for (the same grant resolution
// the spec builder uses, via inboundUsers).
func (s *Server) listOVPNCertsHandler(c *gin.Context) {
	var certs []store.UserOVPNCert
	if err := s.st.DB.Order("issued_at DESC").Find(&certs).Error; err != nil {
		serverError(c, err)
		return
	}
	users := map[string]store.User{}
	if len(certs) > 0 {
		ids := make([]string, 0, len(certs))
		seen := map[string]bool{}
		for _, r := range certs {
			if !seen[r.UserID] {
				seen[r.UserID] = true
				ids = append(ids, r.UserID)
			}
		}
		var us []store.User
		if err := s.st.DB.Where("id IN ?", ids).Find(&us).Error; err != nil {
			serverError(c, err)
			return
		}
		for _, u := range us {
			users[u.ID] = u
		}
	}
	// Inbound reach per user: resolve grants once for all openvpn
	// inbounds. Shadow (share) identities carry composite ids and
	// never match a real user id, so exact matching is correct.
	reach := map[string]int{}
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreOpenVPN).Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	if len(ins) > 0 {
		inIDs := make([]string, len(ins))
		for i, in := range ins {
			inIDs[i] = in.ID
		}
		byInbound, err := s.inboundUsers(inIDs)
		if err != nil {
			serverError(c, err)
			return
		}
		for _, us := range byInbound {
			for _, u := range us {
				if _, ok := users[u.ID]; ok {
					reach[u.ID]++
				}
			}
		}
	}
	now := time.Now()
	out := make([]gin.H, 0, len(certs))
	for i := range certs {
		r := &certs[i]
		u := users[r.UserID]
		nb, na := certTimes(r)
		out = append(out, gin.H{
			"id":     r.ID,
			"userId": r.UserID, "username": u.Username, "email": u.Email,
			"vpnUsername": u.VPNUsername,
			"serial":      r.Serial, "status": ovpnCertStatus(r, now),
			"notBefore": nb, "notAfter": na,
			"issuedAt": r.IssuedAt, "expiresAt": r.ExpiresAt, "revokedAt": r.RevokedAt,
			"deviceId": r.DeviceID, "deviceName": r.DeviceName,
			"inboundCount": reach[r.UserID],
		})
	}
	// Optional server-side search / filter / sort / pagination, with
	// the same q / limit / offset parameters and {items, total}
	// envelope as GET /users. Without paging parameters the whole
	// roster stays a bare array. In paged mode the response also
	// carries the full expiring set (active, ≤30 days left, over the
	// unfiltered roster): the page's warning banner lists those rows
	// and they need not be on the current page.
	_, hasLimit := c.GetQuery("limit")
	_, hasOffset := c.GetQuery("offset")
	q, status := strings.TrimSpace(c.Query("q")), c.Query("status")
	if hasLimit || hasOffset || q != "" || status != "" || c.Query("sort") != "" {
		expiring := make([]gin.H, 0)
		for _, r := range out {
			if ovpnRosterExpiring(r, now) {
				expiring = append(expiring, r)
			}
		}
		if q != "" {
			needle := strings.ToLower(q)
			filtered := make([]gin.H, 0, len(out))
			for _, r := range out {
				hay := strings.ToLower(strings.Join([]string{
					ovpnRowStr(r, "username"), ovpnRowStr(r, "vpnUsername"), ovpnRowStr(r, "serial"),
					ovpnRowStr(r, "deviceId"), ovpnRowStr(r, "deviceName"),
				}, " "))
				if strings.Contains(hay, needle) {
					filtered = append(filtered, r)
				}
			}
			out = filtered
		}
		switch status {
		case "active", "revoked", "expired":
			filtered := make([]gin.H, 0, len(out))
			for _, r := range out {
				if ovpnRowStr(r, "status") == status {
					filtered = append(filtered, r)
				}
			}
			out = filtered
		case "expiring":
			filtered := make([]gin.H, 0, len(out))
			for _, r := range out {
				if ovpnRosterExpiring(r, now) {
					filtered = append(filtered, r)
				}
			}
			out = filtered
		}
		if c.Query("sort") == "expiry" {
			sort.SliceStable(out, func(i, j int) bool {
				return ovpnRowTime(out[i], "expiresAt").Before(ovpnRowTime(out[j], "expiresAt"))
			})
		} else {
			sort.SliceStable(out, func(i, j int) bool {
				return ovpnRowTime(out[i], "issuedAt").After(ovpnRowTime(out[j], "issuedAt"))
			})
		}
		total := len(out)
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
		offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
		if limit <= 0 || limit > 1000 {
			limit = 100
		}
		offset = min(max(offset, 0), total)
		items := out[offset:min(offset+limit, total)]
		if items == nil {
			items = []gin.H{}
		}
		c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "expiring": expiring})
		return
	}
	c.JSON(http.StatusOK, out)
}

// ovpnRosterExpiring reports whether a roster row is an active
// certificate inside the 30-day warning window (design §11 Q7).
func ovpnRosterExpiring(r gin.H, now time.Time) bool {
	if ovpnRowStr(r, "status") != "active" {
		return false
	}
	exp := ovpnRowTime(r, "expiresAt")
	return !exp.IsZero() && !exp.After(now.AddDate(0, 0, 30))
}

func ovpnRowStr(r gin.H, key string) string {
	s, _ := r[key].(string)
	return s
}

func ovpnRowTime(r gin.H, key string) time.Time {
	t, _ := r[key].(time.Time)
	return t
}

// ovpnTrafficHandler aggregates the per-inbound traffic dimension for
// the OpenVPN module page: GET /openvpn/traffic?days=30&user=&inbound=.
// wgTrafficHandler is the WireGuard twin (GET /wireguard/traffic,
// same shapes); both share vpnTrafficHandler, scoped by core.
//
// Only attributed rows (inbound_id <> ”) can appear here. Since
// WireGuard batch 2 there are two per-inbound metering cores, so the
// scope is decided by the CURRENT inbound table: the WireGuard page
// takes exactly the rows of live WireGuard inbounds, and the OpenVPN
// page takes every other attributed row — which keeps a deleted
// OpenVPN inbound's historical rows counting here, as before.
// Traffic settled before the dimension existed — and every other
// core's traffic — sits in unattributed rows and stays visible per
// user on the stats pages; it is NOT missing, it simply has no
// inbound split. The pages say so next to the chart.
//
//   - daily: per-day totals over the window, zero-filled, honouring
//     both filters.
//   - inbounds: per-inbound totals over the window, honouring the user
//     filter only, so the admin can compare inbounds and switch.
//   - topUsers: the biggest users over the window, honouring the
//     inbound filter (all in-scope traffic when unset).
//   - users: everyone with in-scope traffic in the window, for the
//     user picker.
func (s *Server) ovpnTrafficHandler(c *gin.Context) {
	s.vpnTrafficHandler(c, model.CoreOpenVPN)
}

func (s *Server) wgTrafficHandler(c *gin.Context) {
	s.vpnTrafficHandler(c, model.CoreWireGuard)
}

func (s *Server) vpnTrafficHandler(c *gin.Context, coreType model.CoreType) {
	days, ok := positiveQuery(c, "days", 30, 90)
	if !ok {
		return
	}
	userID, inboundID := c.Query("user"), c.Query("inbound")
	now := time.Now().In(s.cfg.Location())
	to := now.Format(dayLayout)
	fromDay := now.AddDate(0, 0, -(days - 1))
	from := fromDay.Format(dayLayout)

	// Core scope (see the handler comment): the live WireGuard
	// inbound ids partition the attributed rows between the two
	// module pages.
	var wgInIDs []string
	s.st.DB.Model(&store.Inbound{}).Where("core = ?", model.CoreWireGuard).Pluck("id", &wgInIDs)
	base := func() *gorm.DB {
		q := realUsers(s.st.DB.Model(&store.TrafficDaily{}).
			Where("day >= ? AND day <= ? AND inbound_id <> ''", from, to))
		if coreType == model.CoreWireGuard {
			if len(wgInIDs) == 0 {
				return q.Where("1 = 0")
			}
			return q.Where("inbound_id IN ?", wgInIDs)
		}
		if len(wgInIDs) > 0 {
			return q.Where("inbound_id NOT IN ?", wgInIDs)
		}
		return q
	}
	type sumRow struct {
		Key  string
		Up   int64
		Down int64
	}
	grouped := func(q *gorm.DB, keyCol string) ([]sumRow, error) {
		var rows []sumRow
		err := q.Select(keyCol + " AS key, COALESCE(SUM(up), 0) AS up, COALESCE(SUM(down), 0) AS down").
			Group(keyCol).Scan(&rows).Error
		return rows, err
	}

	// Daily series, both filters, zero-filled.
	dailyByDay := map[string]sumRow{}
	{
		q := base()
		if userID != "" {
			q = q.Where("user_id = ?", userID)
		}
		if inboundID != "" {
			q = q.Where("inbound_id = ?", inboundID)
		}
		rows, err := grouped(q, "day")
		if err != nil {
			serverError(c, err)
			return
		}
		for _, r := range rows {
			dailyByDay[r.Key] = r
		}
	}
	daily := make([]gin.H, 0, days)
	for i := 0; i < days; i++ {
		d := fromDay.AddDate(0, 0, i).Format(dayLayout)
		r := dailyByDay[d]
		daily = append(daily, gin.H{"day": d, "up": r.Up, "down": r.Down})
	}

	// Inbound metadata for labels (deleted inbounds fall back to their
	// id: their historical rows keep counting).
	inboundMeta := map[string]store.Inbound{}
	nodeNames := map[string]string{}
	{
		var ins []store.Inbound
		s.st.DB.Find(&ins)
		for _, in := range ins {
			inboundMeta[in.ID] = in
		}
		var ns []store.Node
		s.st.DB.Select("id", "name").Find(&ns)
		for _, n := range ns {
			nodeNames[n.ID] = n.Name
		}
	}

	// Per-inbound totals, user filter only.
	inbounds := make([]gin.H, 0)
	{
		q := base()
		if userID != "" {
			q = q.Where("user_id = ?", userID)
		}
		rows, err := grouped(q, "inbound_id")
		if err != nil {
			serverError(c, err)
			return
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Up+rows[i].Down > rows[j].Up+rows[j].Down })
		for _, r := range rows {
			meta := inboundMeta[r.Key]
			inbounds = append(inbounds, gin.H{
				"inboundId": r.Key, "tag": meta.Tag, "nodeId": meta.NodeID, "nodeName": nodeNames[meta.NodeID],
				"up": r.Up, "down": r.Down,
			})
		}
	}

	// User names for the picker and the ranking.
	userNames := map[string]string{}
	{
		var rows []sumRow
		if err := base().Select("user_id AS key, 0 AS up, 0 AS down").Group("user_id").Scan(&rows).Error; err != nil {
			serverError(c, err)
			return
		}
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.Key)
		}
		if len(ids) > 0 {
			var us []store.User
			if err := s.st.DB.Select("id", "username").Where("id IN ?", ids).Find(&us).Error; err != nil {
				serverError(c, err)
				return
			}
			for _, u := range us {
				userNames[u.ID] = u.Username
			}
		}
	}
	users := make([]gin.H, 0, len(userNames))
	for id, name := range userNames {
		users = append(users, gin.H{"userId": id, "username": name})
	}
	sort.Slice(users, func(i, j int) bool { return users[i]["username"].(string) < users[j]["username"].(string) })

	// Top users, inbound filter only.
	topUsers := make([]gin.H, 0)
	{
		q := base()
		if inboundID != "" {
			q = q.Where("inbound_id = ?", inboundID)
		}
		rows, err := grouped(q, "user_id")
		if err != nil {
			serverError(c, err)
			return
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Up+rows[i].Down > rows[j].Up+rows[j].Down })
		if len(rows) > 10 {
			rows = rows[:10]
		}
		for _, r := range rows {
			topUsers = append(topUsers, gin.H{"userId": r.Key, "username": userNames[r.Key], "up": r.Up, "down": r.Down})
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"days": days, "from": from, "to": to,
		"daily": daily, "inbounds": inbounds, "topUsers": topUsers, "users": users,
	})
}
