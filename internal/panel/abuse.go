package panel

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Abuse detection: the simultaneous ip_limit cannot see an account shared
// in rotation (many IPs, never at once), a subscription link passed
// around (many IPs / clients pulling it), one device carrying several
// accounts, or a token being guessed. Recording hooks below are cheap and
// always on; the hourly checks only alert — they never ban — past
// admin-set thresholds (0 = off, the ip_limit convention).

// subEnumThreshold is how many bad-token subscription requests one source
// IP may make in an hour before it counts as enumeration. Legitimate
// clients retry a stale link a handful of times; guessing needs hundreds.
const subEnumThreshold = 60

type subEnumWindow struct {
	start time.Time
	count int
}

func (s *Server) abuseSetting(key string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s.st.GetSetting(key, "0")))
	if n < 0 {
		return 0
	}
	return n
}

// recordIPSightings upserts (user, IP) pairs seen online. Writes are
// throttled in-process to one per pair per 5 minutes: the sightings only
// feed an hourly distinct-count, so last_seen needs no finer grain.
func (s *Server) recordIPSightings(userID string, ips []string, now time.Time) {
	s.abuseMu.Lock()
	if s.sightAt == nil {
		s.sightAt = map[string]time.Time{}
	}
	fresh := make([]store.UserIPSighting, 0, len(ips))
	for _, ip := range ips {
		k := userID + "\x00" + ip
		if t, ok := s.sightAt[k]; ok && now.Sub(t) < 5*time.Minute {
			continue
		}
		s.sightAt[k] = now
		fresh = append(fresh, store.UserIPSighting{UserID: userID, IP: ip, FirstSeen: now, LastSeen: now})
	}
	s.abuseMu.Unlock()
	if len(fresh) == 0 {
		return
	}
	_ = s.st.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "ip"}},
		DoUpdates: clause.AssignmentColumns([]string{"last_seen"}),
	}).Create(&fresh).Error
}

// recordSubFetch aggregates one subscription fetch into the hourly
// (user, IP, UA) counters, throttled in-process to one write per
// combination per minute — the counters only feed distinct counts.
func (s *Server) recordSubFetch(userID, ip, ua string, now time.Time) {
	if len(ua) > 255 {
		ua = ua[:255]
	}
	k := userID + "\x00" + ip + "\x00" + ua
	s.abuseMu.Lock()
	if s.fetchAt == nil {
		s.fetchAt = map[string]time.Time{}
	}
	if t, ok := s.fetchAt[k]; ok && now.Sub(t) < time.Minute {
		s.abuseMu.Unlock()
		return
	}
	s.fetchAt[k] = now
	s.abuseMu.Unlock()
	row := store.SubFetchStat{UserID: userID, Hour: now.Truncate(time.Hour), IP: ip, UA: ua, Count: 1}
	// The increment expression must stay table-qualified: a bare
	// "count + 1" is ambiguous in Postgres's ON CONFLICT DO UPDATE
	// (target row vs EXCLUDED row) and the statement fails outright —
	// the same house style as traffic_inboxes/tag_traffics.
	_ = s.st.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "hour"}, {Name: "ip"}, {Name: "ua"}},
		DoUpdates: clause.Set{{Column: clause.Column{Name: "count"}, Value: gorm.Expr("sub_fetch_stats.count + 1")}},
	}).Create(&row).Error
}

// noteSubEnum counts a bad-token subscription request from ip; crossing
// the hourly threshold alerts the admin once (alertOnce dedupes across
// instances, the counter itself is per-instance).
func (s *Server) noteSubEnum(ip string) {
	now := time.Now()
	s.abuseMu.Lock()
	if s.enumWin == nil {
		s.enumWin = map[string]*subEnumWindow{}
	}
	w := s.enumWin[ip]
	if w == nil || now.Sub(w.start) >= time.Hour {
		w = &subEnumWindow{start: now}
		s.enumWin[ip] = w
	}
	w.count++
	n := w.count
	s.abuseMu.Unlock()
	if n != subEnumThreshold+1 {
		return
	}
	if !s.alertOnce("subenum:"+ip, 6*time.Hour) {
		return
	}
	s.audit("system", "sub.enum", ip, fmt.Sprintf("%d 次无效订阅令牌请求/小时", n), ip)
	s.notify(Event{Kind: "sub_enum", Text: fmt.Sprintf("🕵️ 来源 %s 一小时内请求了 %d 次不存在的订阅令牌，疑似枚举猜测，请留意", ip, n)})
}

// handleDestStats stores one node's per-user destination-shape bucket
// for a finished hour. The agent sends bucket totals (not deltas), so
// the write is an overwrite upsert: a bucket re-sent after a reconnect
// lands with the same values.
func (s *Server) handleDestStats(nodeID string, ds *polarisv1.DestStats) {
	if ds == nil || ds.HourStart <= 0 {
		return
	}
	hour := time.Unix(ds.HourStart, 0).UTC().Truncate(time.Hour)
	rows := make([]store.UserDestStat, 0, len(ds.Users))
	for _, u := range ds.Users {
		if u.UserId == "" {
			continue
		}
		rows = append(rows, store.UserDestStat{
			UserID: u.UserId, Hour: hour, NodeID: nodeID,
			DstIPs: int(u.DistinctDstIps), Connections: int(u.Connections),
			UDPConnections: int(u.UdpConnections), Saturated: u.DstSaturated,
			Approx: u.Approx,
		})
	}
	if len(rows) == 0 {
		return
	}
	_ = s.st.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "hour"}, {Name: "node_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"dst_ips", "connections", "udp_connections", "saturated", "approx"}),
	}).Create(&rows).Error
}

// checkP2PShape flags a user whose connections fan out to many distinct
// destinations hour after hour — the BT/P2P shape. Two thresholds, both
// must be set: how many distinct destination IPs in one hour makes the
// hour "shaped" (abuse_p2p_dst_1h), and how many shaped hours inside
// 24h raise the alert (abuse_p2p_hours_24h). UDP share is evidence in
// the text only, never a condition (pure-TCP P2P exists). The counts
// are lower bounds (sampling misses short connections; a saturated
// dedup set caps the distinct count), which the peak figure shows.
func (s *Server) checkP2PShape(now time.Time, userNames map[string]string) {
	dstThr := s.abuseSetting("abuse_p2p_dst_1h")
	hoursThr := s.abuseSetting("abuse_p2p_hours_24h")
	if dstThr <= 0 || hoursThr <= 0 {
		return
	}
	type cand struct{ UserID string }
	var cands []cand
	s.st.DB.Model(&store.UserDestStat{}).
		Select("user_id").
		Where("hour >= ? AND dst_ips > ?", now.Add(-24*time.Hour), dstThr).
		Group("user_id").Having("COUNT(DISTINCT hour) >= ?", hoursThr).Scan(&cands)
	for _, cd := range cands {
		var rows []store.UserDestStat
		s.st.DB.Where("user_id = ? AND hour >= ? AND dst_ips > ?", cd.UserID, now.Add(-24*time.Hour), dstThr).
			Order("dst_ips DESC").Find(&rows)
		// Qualifying hours: the same (user, hour) may arrive from several
		// nodes; count distinct hours, sum the rest across nodes.
		hours := map[time.Time]bool{}
		var conns, udp int
		approx := false
		for _, r := range rows {
			hours[r.Hour] = true
			conns += r.Connections
			udp += r.UDPConnections
			approx = approx || r.Approx
		}
		if len(hours) < hoursThr {
			continue
		}
		if !s.alertOnce("p2p:"+cd.UserID, 12*time.Hour) {
			continue
		}
		peak := rows[0]
		peakText := fmt.Sprintf("%d", peak.DstIPs)
		if peak.Saturated {
			peakText = "≥" + peakText // the dedup set overflowed: a floor, not the count
		}
		pct := 0
		if conns > 0 {
			pct = udp * 100 / conns
		}
		srcNote := ""
		if approx {
			// Part of the evidence was credited by source-IP ownership
			// (sing-box, batch 2): say so, it is weaker than a core
			// naming the user on every connection.
			srcNote = "；部分数据为 sing-box 近似归属"
		}
		s.notify(Event{Kind: "p2p_shape", UserID: cd.UserID, Text: fmt.Sprintf("🕸️ 用户 %s 近 24 小时有 %d 个小时呈现 P2P 式连接形态：峰值单小时连接了 %s 个不同目标 IP、共 %d 次连接（UDP 占 %d%%%s），疑似 BT/P2P 下载",
			orDefault(userNames[cd.UserID], cd.UserID), len(hours), peakText, conns, pct, srcNote)})
	}
}

// checkAbuse is the hourly abuse sweep: IP churn, simultaneous
// multi-country presence, subscription leak, multi-account devices,
// P2P connection shape, and pruning of the recording tables.
func (s *Server) checkAbuse() {
	now := time.Now().UTC()
	_, userNames := s.names()
	s.checkIPChurn(now, userNames)
	s.checkMultiCountry(now, userNames)
	s.checkSubLeak(now, userNames)
	s.checkMultiAccount(now, userNames)
	s.checkP2PShape(now, userNames)
	s.st.DB.Where("last_seen < ?", now.Add(-7*24*time.Hour)).Delete(&store.UserIPSighting{})
	s.st.DB.Where("hour < ?", now.Add(-7*24*time.Hour)).Delete(&store.SubFetchStat{})
	s.st.DB.Where("hour < ?", now.Add(-7*24*time.Hour)).Delete(&store.UserDestStat{})
	s.abuseMu.Lock()
	for k, t := range s.sightAt {
		if now.Sub(t) > time.Hour {
			delete(s.sightAt, k)
		}
	}
	for k, t := range s.fetchAt {
		if now.Sub(t) > time.Hour {
			delete(s.fetchAt, k)
		}
	}
	for ip, w := range s.enumWin {
		if now.Sub(w.start) > 2*time.Hour {
			delete(s.enumWin, ip)
		}
	}
	s.abuseMu.Unlock()
}

func (s *Server) checkIPChurn(now time.Time, userNames map[string]string) {
	thr := s.abuseSetting("abuse_churn_ips_24h")
	if thr <= 0 {
		return
	}
	type row struct {
		UserID string
		N      int
	}
	var rows []row
	s.st.DB.Model(&store.UserIPSighting{}).
		Select("user_id, COUNT(DISTINCT ip) AS n").
		Where("last_seen >= ?", now.Add(-24*time.Hour)).
		Group("user_id").Having("COUNT(DISTINCT ip) > ?", thr).Scan(&rows)
	for _, r := range rows {
		if !s.alertOnce("churn:"+r.UserID, 12*time.Hour) {
			continue
		}
		s.notify(Event{Kind: "ip_churn", UserID: r.UserID, Text: fmt.Sprintf("🔀 用户 %s 近 24 小时从 %d 个不同 IP 上线过（阈值 %d），疑似轮流共享账号",
			orDefault(userNames[r.UserID], r.UserID), r.N, thr)})
	}
}

// checkMultiCountry flags a user whose currently-online IPs span more
// countries than allowed at once — the strongest sharing signal, since
// one person cannot be in two countries at the same time. It needs the
// route geo database; without one the check silently does nothing.
func (s *Server) checkMultiCountry(now time.Time, userNames map[string]string) {
	minCountries := s.abuseSetting("abuse_geo_countries")
	if minCountries < 2 {
		return
	}
	p, err := readRouteGeoPolicy(s.st.DB)
	if err != nil || !p.Enabled {
		return
	}
	db, _ := s.loadRouteGeo(p.SHA256)
	if db == nil {
		return
	}
	nodeIPs, err := s.ownNodeAddresses()
	if err != nil {
		return // same caution as ip_limit: never judge on a partial exclusion set
	}
	trusted := parseNetList(s.st.GetSetting("ip_limit_trusted", ""))
	var users []store.User
	s.st.DB.Select("id", "online_ips").Where("online_ips IS NOT NULL AND online_ips <> '' AND online_ips <> '[]'").Find(&users)
	for i := range users {
		u := &users[i]
		countries := map[string]bool{}
		for _, ip := range u.OnlineIPs.V {
			if trusted.contains(ip) || nodeIPs.contains(ip) {
				continue
			}
			if cf, _ := cloudflareOwned(ip); cf {
				continue
			}
			if cc := db.Lookup(ip).CountryCode; cc != "" {
				countries[cc] = true
			}
		}
		if len(countries) < minCountries {
			continue
		}
		if !s.alertOnce("geo:"+u.ID, 6*time.Hour) {
			continue
		}
		list := make([]string, 0, len(countries))
		for cc := range countries {
			list = append(list, cc)
		}
		sort.Strings(list)
		s.notify(Event{Kind: "ip_multi_country", UserID: u.ID, Text: fmt.Sprintf("🌍 用户 %s 同时在线的 IP 分布在 %d 个国家/地区（%s），本人不可能同时在多地，疑似共享账号",
			orDefault(userNames[u.ID], u.ID), len(list), strings.Join(list, "、"))})
	}
}

func (s *Server) checkSubLeak(now time.Time, userNames map[string]string) {
	ipThr := s.abuseSetting("abuse_sub_ips_24h")
	uaThr := s.abuseSetting("abuse_sub_uas_24h")
	if ipThr <= 0 && uaThr <= 0 {
		return
	}
	type row struct {
		UserID string
		IPs    int
		UAs    int
	}
	var rows []row
	s.st.DB.Model(&store.SubFetchStat{}).
		Select("user_id, COUNT(DISTINCT ip) AS ips, COUNT(DISTINCT ua) AS uas").
		Where("hour >= ?", now.Add(-24*time.Hour)).
		Group("user_id").Scan(&rows)
	for _, r := range rows {
		if (ipThr <= 0 || r.IPs <= ipThr) && (uaThr <= 0 || r.UAs <= uaThr) {
			continue
		}
		if !s.alertOnce("subleak:"+r.UserID, 12*time.Hour) {
			continue
		}
		s.notify(Event{Kind: "sub_leak", UserID: r.UserID, Text: fmt.Sprintf("🔗 用户 %s 的订阅近 24 小时被 %d 个 IP、用 %d 种客户端拉取，疑似订阅链接外传",
			orDefault(userNames[r.UserID], r.UserID), r.IPs, r.UAs)})
	}
}

// checkMultiAccount flags one physical device (HWID) bound to several
// accounts — trial farming and alt-account matrices. The alert is
// deduped per device for a week; the accounts stay untouched.
func (s *Server) checkMultiAccount(now time.Time, userNames map[string]string) {
	type row struct {
		HWID string `gorm:"column:hwid"` // the namer would read HWID as hw_id
		N    int
	}
	var rows []row
	s.st.DB.Model(&store.UserDevice{}).
		Select("hwid, COUNT(DISTINCT user_id) AS n").
		Where("hwid <> '' AND last_seen >= ?", now.Add(-30*24*time.Hour)).
		Group("hwid").Having("COUNT(DISTINCT user_id) >= 2").Scan(&rows)
	for _, r := range rows {
		if !s.alertOnce("multiacct:"+r.HWID, 7*24*time.Hour) {
			continue
		}
		var devs []store.UserDevice
		s.st.DB.Where("hwid = ?", r.HWID).Order("last_seen DESC").Find(&devs)
		seen := map[string]bool{}
		names := make([]string, 0, len(devs))
		for _, d := range devs {
			if seen[d.UserID] {
				continue
			}
			seen[d.UserID] = true
			names = append(names, orDefault(userNames[d.UserID], d.UserID))
		}
		short := r.HWID
		if len(short) > 8 {
			short = short[:8] + "…"
		}
		s.notify(Event{Kind: "multi_account", Text: fmt.Sprintf("👥 同一设备（HWID %s）绑定了 %d 个账号：%s，疑似小号矩阵或薅试用",
			short, len(names), strings.Join(names, "、"))})
	}
}
