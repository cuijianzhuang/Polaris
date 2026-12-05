package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

func TestDestAggregatorCountsDistinctAndUDP(t *testing.T) {
	a := NewDestAggregator()
	hour := time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC)
	a.Observe("u1", "203.0.113.1", false, hour)
	a.Observe("u1", "203.0.113.1", false, hour.Add(time.Minute)) // same destination again
	a.Observe("u1", "203.0.113.2", true, hour.Add(2*time.Minute))
	a.Observe("u1", "", true, hour.Add(3*time.Minute)) // connection without a destination still counts
	a.Observe("u2", "203.0.113.1", true, hour)
	a.Observe("", "203.0.113.9", false, hour) // no user: dropped

	// The current hour is still open: nothing drains yet.
	if got := a.Drain(hour.Add(30 * time.Minute)); len(got) != 0 {
		t.Fatalf("drained open hour: %+v", got)
	}
	out := a.Drain(hour.Add(time.Hour))
	if len(out) != 2 {
		t.Fatalf("drained: %+v", out)
	}
	byUser := map[string]model.DestHourStat{}
	for _, st := range out {
		byUser[st.UserID] = st
	}
	u1 := byUser["u1"]
	if u1.DistinctDstIPs != 2 || u1.Connections != 4 || u1.UDPConnections != 2 || u1.Saturated {
		t.Fatalf("u1: %+v", u1)
	}
	if u1.HourStart != hour.Truncate(time.Hour).Unix() {
		t.Fatalf("u1 hour: %d", u1.HourStart)
	}
	u2 := byUser["u2"]
	if u2.DistinctDstIPs != 1 || u2.Connections != 1 || u2.UDPConnections != 1 {
		t.Fatalf("u2: %+v", u2)
	}
	// Drained buckets are gone.
	if got := a.Drain(hour.Add(2 * time.Hour)); len(got) != 0 {
		t.Fatalf("second drain: %+v", got)
	}
}

func TestDestAggregatorSaturates(t *testing.T) {
	a := NewDestAggregator()
	hour := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	for i := 0; i < destSetCap+100; i++ {
		a.Observe("u1", fmt.Sprintf("198.51.%d.%d", i/256, i%256), false, hour)
	}
	out := a.Drain(hour.Add(time.Hour))
	if len(out) != 1 {
		t.Fatalf("drained: %+v", out)
	}
	st := out[0]
	if !st.Saturated || st.DistinctDstIPs != destSetCap {
		t.Fatalf("saturated bucket: %+v", st)
	}
	if st.Connections != int64(destSetCap+100) {
		t.Fatalf("connections keep counting past the cap: %+v", st)
	}
}

func TestDestAggregatorHourBucketsSeparate(t *testing.T) {
	a := NewDestAggregator()
	h1 := time.Date(2026, 12, 5, 10, 59, 0, 0, time.UTC)
	a.Observe("u1", "203.0.113.1", false, h1)
	a.Observe("u1", "203.0.113.1", false, h1.Add(2*time.Minute)) // next hour, same destination counts again
	out := a.Drain(h1.Add(62 * time.Minute))                     // both hours finished by now
	if len(out) != 2 || out[0].DistinctDstIPs != 1 || out[1].DistinctDstIPs != 1 {
		t.Fatalf("hour buckets: %+v", out)
	}
}
