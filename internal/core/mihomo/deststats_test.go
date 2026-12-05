package mihomo

import (
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
)

func destConn(id, user, dst, network string) connection {
	c := connection{ID: id}
	c.Metadata.InboundUser = user
	c.Metadata.DestinationIP = dst
	c.Metadata.Network = network
	return c
}

func TestFeedDestStatsCountsOnlyNewConnections(t *testing.T) {
	a := New(core.Options{})
	now := time.Now().UTC()
	snap1 := connectionSnapshot{Connections: []connection{
		destConn("c1", "alice", "203.0.113.1", "tcp"),
		destConn("c2", "alice", "203.0.113.2", "udp"),
		destConn("c3", "", "203.0.113.3", "tcp"), // no user: not attributed
	}}
	a.feedDestStats(snap1, now)
	// Second sample: c1/c2 still live (not new), c4 is new and revisits
	// a known destination over UDP.
	snap2 := connectionSnapshot{Connections: []connection{
		destConn("c1", "alice", "203.0.113.1", "tcp"),
		destConn("c2", "alice", "203.0.113.2", "udp"),
		destConn("c4", "alice", "203.0.113.1", "udp"),
	}}
	a.feedDestStats(snap2, now)

	if !a.DestStatsEnabled() {
		t.Fatal("dest stats should be enabled")
	}
	out := a.CollectDestStats(now.Add(time.Hour))
	if len(out) != 1 {
		t.Fatalf("drained: %+v", out)
	}
	st := out[0]
	if st.UserID != "alice" || st.DistinctDstIPs != 2 || st.Connections != 3 || st.UDPConnections != 2 {
		t.Fatalf("stat: %+v", st)
	}
}
