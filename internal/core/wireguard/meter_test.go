package wireguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// meterFixture renders the standard wgSpec into an adapter over a
// fake ops and returns the pieces the metering tests drive: the
// adapter, the fake, the interface name and alice's public key.
func meterFixture(t *testing.T) (*Adapter, *fakeOps, string, string) {
	t.Helper()
	ops := newFakeOps()
	a := newAdapter(core.Options{}, ops)
	spec := wgSpec(t, false)
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	return a, ops, ifaceName("w1"), spec.Inbounds[0].Users[0].WGPubKey
}

func setPeer(ops *fakeOps, iface, pub string, rx, tx uint64, handshake time.Time) {
	ops.states[iface] = []PeerState{{
		PublicKey: pub, Endpoint: "203.0.113.7:51820",
		LastHandshake: handshake, ReceiveBytes: rx, TransmitBytes: tx,
	}}
}

func collect(t *testing.T, a *Adapter) []model.TrafficDelta {
	t.Helper()
	ds, err := a.CollectTraffic(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// First sighting pins the baseline only; the growth after that is
// booked per user and inbound with the kernel direction mapping
// (received from peer = up, transmitted to peer = down).
func TestWGMeterBaselineThenDeltas(t *testing.T) {
	a, ops, iface, pub := meterFixture(t)
	setPeer(ops, iface, pub, 1000, 2000, time.Now())
	if ds := collect(t, a); len(ds) != 0 {
		t.Fatalf("first collect = %+v, want baseline only (no deltas)", ds)
	}
	setPeer(ops, iface, pub, 1500, 2600, time.Now())
	ds := collect(t, a)
	if len(ds) != 1 || ds[0].UserID != "alice" || ds[0].InboundID != "w1" || ds[0].Up != 500 || ds[0].Down != 600 {
		t.Fatalf("second collect = %+v, want one delta alice/w1 up=500 down=600", ds)
	}
	if ds := collect(t, a); len(ds) != 0 {
		t.Fatalf("unchanged collect = %+v, want no deltas", ds)
	}
}

// A counter that goes backwards means the counter reset (interface
// rebuilt / node rebooted): the current value is the growth since
// the reset.
func TestWGMeterCounterReset(t *testing.T) {
	a, ops, iface, pub := meterFixture(t)
	setPeer(ops, iface, pub, 1000, 2000, time.Now())
	collect(t, a) // baseline
	setPeer(ops, iface, pub, 100, 50, time.Now())
	ds := collect(t, a)
	if len(ds) != 1 || ds[0].Up != 100 || ds[0].Down != 50 {
		t.Fatalf("after reset collect = %+v, want delta up=100 down=50 (counted from zero)", ds)
	}
}

// A peer that disappears was booked up to the last read — nothing
// remains to settle — and its baseline is dropped: when it comes
// back it is a first sighting again, not a giant catch-up delta.
func TestWGMeterPeerDisappearsAndReturns(t *testing.T) {
	a, ops, iface, pub := meterFixture(t)
	setPeer(ops, iface, pub, 1000, 2000, time.Now())
	collect(t, a) // baseline
	setPeer(ops, iface, pub, 1100, 2100, time.Now())
	if ds := collect(t, a); len(ds) != 1 || ds[0].Up != 100 || ds[0].Down != 100 {
		t.Fatalf("growth collect = %+v, want up=100 down=100", ds)
	}
	ops.states[iface] = nil // peer gone
	if ds := collect(t, a); len(ds) != 0 {
		t.Fatalf("disappeared collect = %+v, want no deltas (settled at last read)", ds)
	}
	setPeer(ops, iface, pub, 5000, 6000, time.Now()) // back, counters elsewhere
	if ds := collect(t, a); len(ds) != 0 {
		t.Fatalf("returned collect = %+v, want fresh baseline (no deltas)", ds)
	}
	setPeer(ops, iface, pub, 5100, 6000, time.Now())
	if ds := collect(t, a); len(ds) != 1 || ds[0].Up != 100 || ds[0].Down != 0 {
		t.Fatalf("after return collect = %+v, want up=100 down=0", ds)
	}
}

// A failed peer-table read keeps the baselines pinned: the next
// successful read books the whole interval exactly once.
func TestWGMeterReadErrorKeepsBaseline(t *testing.T) {
	a, ops, iface, pub := meterFixture(t)
	setPeer(ops, iface, pub, 1000, 2000, time.Now())
	collect(t, a) // baseline
	ops.peersErr = errors.New("device gone")
	setPeer(ops, iface, pub, 1500, 2600, time.Now())
	if ds := collect(t, a); len(ds) != 0 {
		t.Fatalf("errored collect = %+v, want no deltas", ds)
	}
	ops.peersErr = nil
	if ds := collect(t, a); len(ds) != 1 || ds[0].Up != 500 || ds[0].Down != 600 {
		t.Fatalf("recovered collect = %+v, want the whole interval up=500 down=600", ds)
	}
}

// Peers the spec does not carry are never attributed, however much
// they count.
func TestWGMeterIgnoresUnknownPeers(t *testing.T) {
	a, ops, iface, _ := meterFixture(t)
	stranger := testKey(t)
	setPeer(ops, iface, stranger, 1000, 2000, time.Now())
	collect(t, a)
	setPeer(ops, iface, stranger, 9000, 9000, time.Now())
	if ds := collect(t, a); len(ds) != 0 {
		t.Fatalf("unknown peer collect = %+v, want no deltas", ds)
	}
}

// Online = handshake within 180s. OnlineIPs and the session rows
// share that definition; the session row carries the kernel's
// cumulative counters, endpoint and handshake for the panel.
func TestWGOnlineIPsAndSessions(t *testing.T) {
	a, ops, iface, pub := meterFixture(t)
	ctx := context.Background()
	setPeer(ops, iface, pub, 1234, 5678, time.Now().Add(-30*time.Second))
	ips, err := a.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips["alice"]) != 1 || ips["alice"][0] != "10.13.0.2" {
		t.Fatalf("OnlineIPs = %+v, want alice -> [10.13.0.2]", ips)
	}
	rows, err := a.OnlineWGSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("sessions = %+v, want one row", rows)
	}
	r := rows[0]
	if r.UserID != "alice" || r.InboundID != "w1" || r.PubKey != pub || r.VirtualIP != "10.13.0.2" ||
		r.Endpoint != "203.0.113.7:51820" || r.BytesIn != 1234 || r.BytesOut != 5678 || r.LastHandshake == 0 {
		t.Fatalf("session row = %+v, want alice/w1 with counters 1234/5678", r)
	}

	// Stale handshake (10 minutes): offline everywhere.
	setPeer(ops, iface, pub, 1234, 5678, time.Now().Add(-10*time.Minute))
	if ips, _ := a.OnlineIPs(ctx); len(ips) != 0 {
		t.Fatalf("stale OnlineIPs = %+v, want empty", ips)
	}
	if rows, _ := a.OnlineWGSessions(ctx); len(rows) != 0 {
		t.Fatalf("stale sessions = %+v, want empty", rows)
	}

	// Never handshaked: offline.
	setPeer(ops, iface, pub, 0, 0, time.Time{})
	if rows, _ := a.OnlineWGSessions(ctx); len(rows) != 0 {
		t.Fatalf("never-handshaked sessions = %+v, want empty", rows)
	}
}
