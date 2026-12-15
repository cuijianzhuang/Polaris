package openvpn

import (
	"context"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// Metering keeps the inbound dimension: the same user connected to
// two inbounds (two daemons) yields two deltas, each carrying its own
// inbound's panel ID, instead of one merged per-user delta.
func TestCollectTrafficAttributesInbound(t *testing.T) {
	a := New(core.Options{WorkDir: t.TempDir()})
	mkInst := func(tag, inbound string, cum, credited [2]uint64) *instance {
		m := newMeterState()
		m.live = true // feed path only; no status fallback dial
		m.cnOf[1] = "alice"
		m.cum[1] = cum
		m.credited[1] = credited
		return &instance{tag: tag, inboundID: inbound, users: map[string]string{"alice": "u1"}, meter: m}
	}
	a.insts["ovpn-a"] = mkInst("ovpn-a", "i1", [2]uint64{300, 500}, [2]uint64{100, 200})
	a.insts["ovpn-b"] = mkInst("ovpn-b", "i2", [2]uint64{50, 70}, [2]uint64{10, 20})

	ds, err := a.CollectTraffic(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]int64{}
	for _, d := range ds {
		if d.UserID != "u1" {
			t.Fatalf("delta user = %q", d.UserID)
		}
		got[d.InboundID] = [2]int64{d.Up, d.Down}
	}
	want := map[string][2]int64{"i1": {200, 300}, "i2": {40, 50}}
	if len(got) != len(want) {
		t.Fatalf("deltas = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("delta[%q] = %v, want %v", k, got[k], v)
		}
	}
}
