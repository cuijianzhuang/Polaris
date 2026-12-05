package singbox

import (
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Destination-shape aggregation for official sing-box builds (design
// docs/design/p2p-shape-detection.md §4.4, batch 2). The Clash API names
// no user on a connection — only its source IP — so attribution here is
// approximate by construction: a new connection is credited to a user
// only when its source IP currently belongs to exactly one online user
// (per the log-derived OnlineIPs snapshot in online.go). Connections
// whose source IP is shared by several users, or by none, are dropped
// and counted in destDropped; the buckets this produces are marked
// approx end to end so the panel can label the evidence weaker than
// mihomo's native per-connection user. Builds with v2ray_api never poll
// the Clash API and produce no shape data at all.

// feedDestStats observes connections that were absent from the previous
// Clash poll as new connections in the aggregator. Called from
// clashTraffic with a.mu held, before a.conns is replaced. Connections
// opened and closed between two polls are never observed, so — as with
// mihomo's sampling — every count is a lower bound.
func (a *Adapter) feedDestStats(conns []clashConn, now time.Time) {
	// Invert the online snapshot once per poll: source IP -> its users.
	byIP := map[string][]string{}
	for user, ips := range a.online.online(now) {
		for _, ip := range ips {
			byIP[ip] = append(byIP[ip], user)
		}
	}
	for _, c := range conns {
		if c.ID == "" {
			continue
		}
		if _, known := a.conns[c.ID]; known {
			continue
		}
		src := c.Metadata.SourceIP
		if src == "" {
			continue // not a client connection; nothing to attribute
		}
		users := byIP[src]
		if len(users) != 1 {
			a.destDropped.Add(1)
			continue
		}
		dst := c.Metadata.DestinationIP
		if dst == "" {
			dst = c.Metadata.Host
		}
		a.destAgg.Observe(users[0], dst, strings.EqualFold(c.Metadata.Network, "udp"), now)
	}
}

// CollectDestStats drains the finished destination-shape hour buckets
// for the agent to report. Implements core.DestStatsSource.
func (a *Adapter) CollectDestStats(now time.Time) []model.DestHourStat {
	return a.destAgg.Drain(now)
}

// DestStatsEnabled reports whether this build can produce shape data:
// only official builds (no v2ray_api) poll the Clash API at all.
func (a *Adapter) DestStatsEnabled() bool { return !a.stats && a.secret != "" }
