package panel

import (
	"strings"
	"testing"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/store"
)

func TestHandleDestStatsUpsert(t *testing.T) {
	s := newTestServer(t)
	hour := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour)
	mk := func(dst, conns int64) *polarisv1.DestStats {
		return &polarisv1.DestStats{HourStart: hour.Unix(), Users: []*polarisv1.UserDestStat{
			{UserId: "u1", DistinctDstIps: dst, Connections: conns, UdpConnections: 10},
			{UserId: "", DistinctDstIps: 5}, // no user: skipped
		}}
	}
	s.handleDestStats("n1", mk(100, 200))
	s.handleDestStats("n1", mk(150, 260)) // re-sent bucket overwrites, never doubles
	s.handleDestStats("n1", nil)
	s.handleDestStats("n1", &polarisv1.DestStats{})
	var rows []store.UserDestStat
	s.st.DB.Find(&rows)
	if len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.DstIPs != 150 || r.Connections != 260 || r.UDPConnections != 10 || r.NodeID != "n1" || !r.Hour.Equal(hour) {
		t.Fatalf("row: %+v", r)
	}
}

func seedShapedHours(t *testing.T, s *Server, userID string, hours int, dst, conns, udp int) {
	t.Helper()
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	for i := 0; i < hours; i++ {
		s.st.DB.Create(&store.UserDestStat{
			UserID: userID, Hour: base.Add(-time.Duration(i) * time.Hour), NodeID: "n1",
			DstIPs: dst, Connections: conns, UDPConnections: udp,
		})
	}
}

func TestP2PShapeAlert(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	db := s.st.DB
	db.Create(&store.User{ID: "u1", Username: "alice", Status: "active"})
	db.Create(&store.User{ID: "u2", Username: "bob", Status: "active"})
	// alice: three shaped hours in the last day; bob: a single hot hour.
	seedShapedHours(t, s, "u1", 3, 900, 1000, 600)
	seedShapedHours(t, s, "u2", 1, 5000, 9000, 9000)
	s.st.SetSetting("abuse_p2p_dst_1h", "800")
	s.st.SetSetting("abuse_p2p_hours_24h", "3")
	s.checkAbuse()
	txt := next(t, ch)
	if !strings.Contains(txt, "alice") || !strings.Contains(txt, "3 个小时") || !strings.Contains(txt, "900") || !strings.Contains(txt, "UDP 占 60%") {
		t.Fatalf("p2p alert: %q", txt)
	}
	select {
	case e := <-ch:
		t.Fatalf("unexpected second alert: %q", e.Text)
	default:
	}
}

// TestP2PShapeApproxNote: buckets attributed approximately (sing-box
// batch 2) keep the flag through the upsert, and the alert text names
// the weaker source.
func TestP2PShapeApproxNote(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	hour := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour)
	s.handleDestStats("n1", &polarisv1.DestStats{HourStart: hour.Unix(), Users: []*polarisv1.UserDestStat{
		{UserId: "u1", DistinctDstIps: 900, Connections: 1000, UdpConnections: 500, Approx: true},
	}})
	var row store.UserDestStat
	if err := s.st.DB.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if !row.Approx {
		t.Fatal("approx flag lost in the upsert")
	}
	s.st.DB.Create(&store.User{ID: "u1", Username: "alice", Status: "active"})
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	for i := 0; i < 3; i++ {
		s.st.DB.Create(&store.UserDestStat{
			UserID: "u1", Hour: base.Add(-time.Duration(i) * time.Hour), NodeID: "n1",
			DstIPs: 900, Connections: 1000, UDPConnections: 500, Approx: i == 0,
		})
	}
	s.st.SetSetting("abuse_p2p_dst_1h", "800")
	s.st.SetSetting("abuse_p2p_hours_24h", "3")
	s.checkAbuse()
	if txt := next(t, ch); !strings.Contains(txt, "近似归属") {
		t.Fatalf("alert should name the approx source: %q", txt)
	}
}

func TestP2PShapeDisabledAndBelowHours(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	s.st.DB.Create(&store.User{ID: "u1", Username: "alice", Status: "active"})
	seedShapedHours(t, s, "u1", 5, 2000, 3000, 3000)
	// Both thresholds default to 0 = off.
	s.checkAbuse()
	select {
	case e := <-ch:
		t.Fatalf("alert while disabled: %q", e.Text)
	default:
	}
	// One threshold set is not enough.
	s.st.SetSetting("abuse_p2p_dst_1h", "800")
	s.checkAbuse()
	select {
	case e := <-ch:
		t.Fatalf("alert with hours threshold off: %q", e.Text)
	default:
	}
	// Hours threshold above the seeded count: still quiet.
	s.st.SetSetting("abuse_p2p_hours_24h", "6")
	s.checkAbuse()
	select {
	case e := <-ch:
		t.Fatalf("alert below hours threshold: %q", e.Text)
	default:
	}
}
