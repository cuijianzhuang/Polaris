package panel

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// handleOnlineIPs records source IPs and enforces ip_limit. Nodes report
// every 20 seconds, so a steady snapshot must not rewrite user rows: only a
// changed IP list is written, and online_at is refreshed in one batch.
func (s *Server) handleOnlineIPs(nodeID string, m *polarisv1.OnlineIPs) {
	banMinutes, _ := strconv.Atoi(s.st.GetSetting("ip_ban_minutes", "0"))
	trusted := parseNetList(s.st.GetSetting("ip_limit_trusted", ""))
	nodeIPs, err := s.ownNodeAddresses()
	if err != nil {
		return
	} // Do not risk banning clients with an incomplete exclusion set.
	allowed := s.nodeUsers(nodeID)
	// Collect first so the users table is read in one query instead of one
	// select per user on every report from every node.
	type report struct {
		id    string
		ips   []string
		seen  []string // ips minus the exclusions below: sighting material
		live  bool
		count int
	}
	var reports []report
	ids := make([]string, 0, len(m.Users))
	for _, u := range m.Users {
		if u == nil {
			continue
		}
		if !allowed[u.UserId] {
			continue // not a user of this node
		}
		ips := normalizedOnlineIPs(u.Ips)
		// Reject malformed nonempty reports without clearing a valid snapshot.
		if len(u.Ips) > 0 && len(ips) == 0 {
			continue
		}
		// Rich OpenVPN session rows ride this same report (newer
		// agents only); keep the latest set per node for the module
		// page's session view. A report without them (old agent)
		// leaves any previous rows to age out on the online window.
		if u.OvpnSessions != nil {
			rows := make([]ovpnRichSession, 0, len(u.OvpnSessions))
			for _, rs := range u.OvpnSessions {
				if rs == nil || rs.VirtualIp == "" {
					continue
				}
				row := ovpnRichSession{
					InboundID: rs.InboundId, CN: rs.Cn, VirtualIP: rs.VirtualIp,
					RealAddr: rs.RealAddr, BytesIn: rs.BytesIn, BytesOut: rs.BytesOut,
					LastSeen: time.Now(),
				}
				if rs.ConnectedSince > 0 {
					row.ConnectedSince = time.Unix(rs.ConnectedSince, 0)
				}
				rows = append(rows, row)
			}
			s.setOVPNSessions(u.UserId, nodeID, rows, time.Now())
		}
		// WireGuard peer session rows ride this same report too
		// (batch 2); same keep-latest-per-node handling.
		if u.WgSessions != nil {
			rows := make([]wgRichSession, 0, len(u.WgSessions))
			for _, rs := range u.WgSessions {
				if rs == nil || rs.PubKey == "" {
					continue
				}
				row := wgRichSession{
					InboundID: rs.InboundId, PubKey: rs.PubKey, VirtualIP: rs.VirtualIp,
					Endpoint: rs.Endpoint, BytesIn: rs.BytesIn, BytesOut: rs.BytesOut,
					LastSeen: time.Now(),
				}
				if rs.LastHandshake > 0 {
					row.LastHandshake = time.Unix(rs.LastHandshake, 0)
				}
				rows = append(rows, row)
			}
			s.setWGSessions(u.UserId, nodeID, rows, time.Now())
		}
		list := s.shared.setNodeIPs(u.UserId, nodeID, ips, time.Now())
		list = normalizedOnlineIPs(list)
		sort.Strings(list)
		counted := 0
		var seen []string
		for _, ip := range list {
			// A Cloudflare edge address is the CDN, not a device: cores that
			// cannot read the visitor's address report one per connection.
			// One of our own nodes is a relay hop or an origin fetch, likewise
			// not a device; counting it would charge the subscriber an extra
			// slot per chained path.
			if cf, _ := cloudflareOwned(ip); !trusted.contains(ip) && !cf && !nodeIPs.contains(ip) {
				counted++
				seen = append(seen, ip)
			}
		}
		reports = append(reports, report{id: u.UserId, ips: list, seen: seen, live: len(ips) > 0, count: counted})
		ids = append(ids, u.UserId)
	}
	if len(reports) == 0 {
		return
	}
	// Read in ID order, in chunks: one statement holds at most settleBatch
	// binds (SQLite's limit), and every multi-row write below then takes row
	// locks in the same order as settlement, so two nodes reporting the same
	// users at once cannot deadlock.
	slices.Sort(ids)
	byID := make(map[string]*store.User, len(ids))
	for start := 0; start < len(ids); start += settleBatch {
		var users []store.User
		if err := s.st.DB.Where("id IN ?", ids[start:min(start+settleBatch, len(ids))]).Find(&users).Error; err != nil {
			return
		}
		for i := range users {
			byID[users[i].ID] = &users[i]
		}
	}
	now := time.Now().UTC()
	// online_at only needs one statement for the whole report, and the IP
	// snapshot only changes when a device connects or disconnects: a steady
	// node report must not rewrite every user row every 20 seconds.
	var live, changed []string
	ipsByUser := map[string][]string{}
	for _, r := range reports {
		user := byID[r.id]
		if user == nil {
			continue
		}
		if !slices.Equal(user.OnlineIPs.V, r.ips) {
			// Stored lists are already normalized and sorted, so this compares
			// the exact value. A NULL column and an empty report both read as
			// empty: only the first (visible) form is ever written.
			changed = append(changed, user.ID)
			ipsByUser[user.ID] = r.ips
		}
		if r.live {
			live = append(live, user.ID)
		}
		if len(r.seen) > 0 {
			s.recordIPSightings(user.ID, r.seen, now)
		}
		if user.IPLimit > 0 && r.count > user.IPLimit {
			if s.alertOnce("ip:"+user.ID, 10*time.Minute) {
				s.audit("system", "user.ip_limit", user.Username, fmt.Sprintf("%d IPs > limit %d: %s", r.count, user.IPLimit, strings.Join(r.ips, ", ")), "")
				s.notify(Event{Kind: "ip_limit", UserID: user.ID, Text: fmt.Sprintf("🚨 用户 %s 同时在线 IP %d 个（不含受信任地址），超过限制 %d", user.Username, r.count, user.IPLimit)})
			}
			if banMinutes > 0 && user.BannedUntil == nil {
				until := now.Add(time.Duration(banMinutes) * time.Minute)
				s.st.DB.Model(&store.User{}).Where("id = ?", user.ID).Update("banned_until", until)
				s.MarkDirty("ip limit ban", s.nodesForUsers(user.ID)...)
			}
		}
	}
	// Write the snapshots after the loop and in ID order. Each chunk also keeps
	// the statement under SQLite's bind limit when many devices change at once.
	for start := 0; start < len(changed); start += settleBatch {
		batch := changed[start:min(start+settleBatch, len(changed))]
		var sb strings.Builder
		sb.WriteString("CASE id")
		args := make([]any, 0, 2*len(batch))
		for _, id := range batch {
			sb.WriteString(" WHEN ? THEN ?")
			// Bind the JSON text directly: the CASE result is assigned to a
			// TEXT column, and the snapshot is always a JSON array.
			args = append(args, id, string(marshalOnlineIPs(ipsByUser[id])))
		}
		sb.WriteString(" END")
		s.warnWrite("online ips", s.st.DB.Model(&store.User{}).Where("id IN ?", batch).
			Update("online_ips", gorm.Expr(sb.String(), args...)).Error)
	}
	// One statement per chunk instead of one per user. Keep the parameter count
	// under SQLite's bind limit, as settlement batches do.
	for start := 0; start < len(live); start += settleBatch {
		batch := live[start:min(start+settleBatch, len(live))]
		s.warnWrite("online timeout", s.st.DB.Model(&store.User{}).Where("id IN ?", batch).Update("online_at", now).Error)
	}
}

// marshalOnlineIPs encodes a snapshot as the JSON text store.JSON writes.
func marshalOnlineIPs(ips []string) []byte {
	if ips == nil {
		ips = []string{}
	}
	b, err := json.Marshal(ips)
	if err != nil {
		return []byte("[]") // cannot happen for []string, but never write NULL
	}
	return b
}

// alertOnce reports whether an alert for key may fire now (once per every,
// across panel instances when Redis is configured).
func (s *Server) alertOnce(key string, every time.Duration) bool {
	return s.shared.once(key, every)
}

// onlineIPWindow is how long a reported source IP counts as online. Agents
// report every 20 seconds and only list users that have connections, so an
// IP that stops being reported is gone after three missed reports.
const onlineIPWindow = 75 * time.Second

// netList is a set of IPs / CIDRs (trusted addresses exempt from ip_limit,
// e.g. a home or office egress shared by several devices).
type netList []netip.Prefix

func parseNetList(s string) netList {
	var out netList
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == '\r' }) {
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(f); err == nil {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

func (l netList) contains(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range l {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// isTagCounter reports a per-inbound / per-outbound counter in a traffic
// delta (see core.TagPrefixInbound).
func isTagCounter(id string) bool {
	return strings.HasPrefix(id, core.TagPrefixInbound) || strings.HasPrefix(id, core.TagPrefixOutbound)
}

// maxCounterTag matches the size of the tag column in tag_traffics and
// tag_traffic_dailies.
const maxCounterTag = 128

// validTagCounter accepts "inbound>>>tag" / "outbound>>>tag" counters whose
// tag is non-empty, valid UTF-8 and fits the tag column.
func validTagCounter(id string) bool {
	_, tag, ok := strings.Cut(id, ">>>")
	return ok && tag != "" && len([]rune(tag)) <= maxCounterTag && utf8.ValidString(tag)
}

// realUsers keeps the rows of real users: chain service accounts carry
// traffic another node already counted for its user (a hop through this
// node), so totals and rankings would count it twice. Per-node views keep
// them, since the hop is load on that node.
func realUsers(q *gorm.DB) *gorm.DB {
	return q.Where("user_id NOT IN (SELECT id FROM users WHERE is_service = ?)", true)
}
