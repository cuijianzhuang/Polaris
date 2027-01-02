package agent

import (
	"context"
	"strings"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Slow per-user core queries must not occupy the resource heartbeat loop.
// Run them sequentially, so even a slow core cannot spawn overlapping scans.
func (a *Agent) onlineIPsLoop(ctx context.Context) {
	t := time.NewTicker(a.cfg.OnlineIPs)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.sendOnlineIPs(ctx)
		}
	}
}

func (a *Agent) sendOnlineIPs(ctx context.Context) {
	// Game session observation runs on this loop's cadence and must
	// not be skipped when nobody has online IPs to report: auth
	// events are drained (and would otherwise pile up in the core)
	// and calibrations close sessions even on an otherwise quiet
	// node.
	var events, counts map[string]int
	countsOK := false
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.GameSessionSource)
		if !ok {
			continue
		}
		for u, n := range src.DrainGameAuthEvents() {
			if events == nil {
				events = map[string]int{}
			}
			events[u] += n
		}
		if c, err := src.GameOnlineCounts(ctx); err == nil {
			countsOK = true
			for u, n := range c {
				if counts == nil {
					counts = map[string]int{}
				}
				counts[u] += n
			}
		}
	}
	if a.game != nil && (events != nil || countsOK) {
		a.game.observe(events, counts, countsOK, time.Now())
	}
	// Rich OpenVPN session rows ride the same report: the adapter's
	// management status already knows each tunnel IP's real address,
	// byte counters and connect time, which the plain IP list drops.
	ovpnSessions := map[string][]*polarisv1.OVPNSession{}
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.OVPNSessionSource)
		if !ok {
			continue
		}
		sessions, err := src.OnlineSessions(ctx)
		if err != nil {
			continue
		}
		for _, s := range sessions {
			if strings.HasSuffix(s.UserID, model.LimitAlias) || model.IsDiagnosticCounter(s.UserID) {
				continue
			}
			ovpnSessions[s.UserID] = append(ovpnSessions[s.UserID], &polarisv1.OVPNSession{
				InboundId: s.InboundID, Cn: s.CN, VirtualIp: s.VirtualIP, RealAddr: s.RealAddr,
				BytesIn: s.BytesIn, BytesOut: s.BytesOut, ConnectedSince: s.ConnectedSince,
			})
		}
	}
	// WireGuard peer session rows ride the same report too: the
	// kernel peer table knows each peer's endpoint, counters and
	// last handshake.
	wgSessions := map[string][]*polarisv1.WGSession{}
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.WGSessionSource)
		if !ok {
			continue
		}
		sessions, err := src.OnlineWGSessions(ctx)
		if err != nil {
			continue
		}
		for _, s := range sessions {
			if strings.HasSuffix(s.UserID, model.LimitAlias) || model.IsDiagnosticCounter(s.UserID) {
				continue
			}
			wgSessions[s.UserID] = append(wgSessions[s.UserID], &polarisv1.WGSession{
				InboundId: s.InboundID, PubKey: s.PubKey, VirtualIp: s.VirtualIP, Endpoint: s.Endpoint,
				BytesIn: s.BytesIn, BytesOut: s.BytesOut, LastHandshake: s.LastHandshake,
			})
		}
	}
	merged := map[string]map[string]bool{}
	for _, m := range a.coreSnapshot() {
		ips, err := m.adapter.OnlineIPs(ctx)
		if err != nil {
			continue
		}
		for u, list := range ips {
			if strings.HasSuffix(u, model.LimitAlias) || model.IsDiagnosticCounter(u) {
				continue // the limiter's own loopback connections
			}
			if merged[u] == nil {
				merged[u] = map[string]bool{}
			}
			for _, ip := range list {
				merged[u][ip] = true
			}
		}
	}
	if len(merged) == 0 && len(ovpnSessions) == 0 && len(wgSessions) == 0 {
		return
	}
	msg := &polarisv1.OnlineIPs{}
	users := map[string]bool{}
	for u := range merged {
		users[u] = true
	}
	for u := range ovpnSessions {
		users[u] = true
	}
	for u := range wgSessions {
		users[u] = true
	}
	for u := range users {
		x := &polarisv1.UserIPs{UserId: u, Connections: int32(counts[u]), OvpnSessions: ovpnSessions[u], WgSessions: wgSessions[u]}
		for ip := range merged[u] {
			x.Ips = append(x.Ips, ip)
		}
		msg.Users = append(msg.Users, x)
	}
	_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_OnlineIps{OnlineIps: msg}})
}

// Destination-shape aggregates close on the hour; a one-minute loop is
// plenty to ship the finished buckets. They ride the Connect stream, not
// the traffic queue: a bucket lost to a disconnect is one missing hour
// in a 24-hour persistence check, not a billing error.
func (a *Agent) destStatsLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.sendDestStats()
		}
	}
}

func (a *Agent) sendDestStats() {
	now := time.Now().UTC()
	byHour := map[int64][]*polarisv1.UserDestStat{}
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.DestStatsSource)
		if !ok {
			continue
		}
		for _, st := range src.CollectDestStats(now) {
			if strings.HasSuffix(st.UserID, model.LimitAlias) || model.IsDiagnosticCounter(st.UserID) {
				continue // the limiter's own loopback connections, as in sendOnlineIPs
			}
			byHour[st.HourStart] = append(byHour[st.HourStart], &polarisv1.UserDestStat{
				UserId: st.UserID, DistinctDstIps: st.DistinctDstIPs, Connections: st.Connections,
				UdpConnections: st.UDPConnections, DstSaturated: st.Saturated, Approx: st.Approx,
			})
		}
	}
	for hour, users := range byHour {
		msg := &polarisv1.DestStats{HourStart: hour, Users: users}
		_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_DestStats{DestStats: msg}})
	}
}
