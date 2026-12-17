package panel

import (
	"testing"
	"time"
)

// Live session rates come from the counter delta between successive
// agent reports of the same connection: the first report has no
// rate, the second yields bytes/elapsed, a reconnect (new connect
// stamp) starts over, and a backwards counter reads as zero.
func TestOVPNSessionRates(t *testing.T) {
	s := &Server{}
	t0 := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	since := t0.Add(-time.Minute)
	mk := func(in, out uint64, since time.Time, at time.Time) []ovpnRichSession {
		return []ovpnRichSession{{
			InboundID: "in1", CN: "alice", VirtualIP: "10.12.0.2",
			BytesIn: in, BytesOut: out, ConnectedSince: since, LastSeen: at,
		}}
	}
	rate := func() ovpnRichSession {
		t.Helper()
		rows := s.ovpnSess["u1"]["n1"]
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		return rows[0]
	}

	s.setOVPNSessions("u1", "n1", mk(1000, 2000, since, t0), t0)
	if r := rate(); r.Rated {
		t.Fatalf("first report rated: %+v", r)
	}

	s.setOVPNSessions("u1", "n1", mk(3000, 6000, since, t0.Add(20*time.Second)), t0.Add(20*time.Second))
	if r := rate(); !r.Rated || r.UpBps != 100 || r.DownBps != 200 {
		t.Fatalf("second report = %+v, want rated 100/200", r)
	}

	// A report 1s later carries the previous rates over (no spike).
	s.setOVPNSessions("u1", "n1", mk(3100, 6200, since, t0.Add(21*time.Second)), t0.Add(21*time.Second))
	if r := rate(); !r.Rated || r.UpBps != 100 || r.DownBps != 200 {
		t.Fatalf("quick report = %+v, want carried 100/200", r)
	}

	// Counter going backwards reads as zero, never a wrapped rate.
	s.setOVPNSessions("u1", "n1", mk(10, 20, since, t0.Add(60*time.Second)), t0.Add(60*time.Second))
	if r := rate(); !r.Rated || r.UpBps != 0 || r.DownBps != 0 {
		t.Fatalf("backwards counter = %+v, want rated 0/0", r)
	}

	// A reconnect (new connect stamp, same virtual IP) starts over.
	since2 := t0.Add(2 * time.Minute)
	s.setOVPNSessions("u1", "n1", mk(500, 500, since2, t0.Add(3*time.Minute)), t0.Add(3*time.Minute))
	if r := rate(); r.Rated {
		t.Fatalf("reconnected session rated from old connection: %+v", r)
	}
}
