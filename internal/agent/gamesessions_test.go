package agent

import (
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Game session bookkeeping (design game-acceleration D6): auth events
// open sessions authoritatively, /online counts calibrate and close,
// accrual is connection-weighted on monotonic readings, deltas are
// cumulative with per-session sequences.

var gameT0 = time.Unix(1_700_000_000, 0)

func TestGameSessionAuthOpensAndAccrues(t *testing.T) {
	g := newGameSessions("node1")
	g.observe(map[string]int{"u1#game": 1}, nil, false, gameT0)
	ds := g.deltas(gameT0.Add(30 * time.Second))
	if len(ds) != 1 {
		t.Fatalf("deltas %d, want 1", len(ds))
	}
	d := ds[0]
	if d.Identity != "u1#game" || d.Seconds != 30 || d.Closed || d.Seq != 1 {
		t.Fatalf("delta %+v", d)
	}
	if d.SessionId == "" || d.SessionId == "node1-" {
		t.Fatalf("session id %q", d.SessionId)
	}
	// Nothing new accrued: no further delta.
	if ds := g.deltas(gameT0.Add(30 * time.Second)); len(ds) != 0 {
		t.Fatalf("idle deltas %v", ds)
	}
	// Accrual resumes; the sequence increments and stays cumulative.
	ds = g.deltas(gameT0.Add(75 * time.Second))
	if len(ds) != 1 || ds[0].Seconds != 75 || ds[0].Seq != 2 {
		t.Fatalf("delta %+v", ds)
	}
}

// A connection that lives and dies between two calibrations still
// bills: the auth event opened it, the zero count closes it, and the
// final delta carries at least one second (the panel's minimum
// minute does the rest).
func TestGameSessionShortSessionNotMissed(t *testing.T) {
	g := newGameSessions("node1")
	g.observe(map[string]int{"u1#game": 1}, map[string]int{"u1#game": 1}, true, gameT0)
	g.observe(nil, map[string]int{}, true, gameT0.Add(3*time.Second))
	ds := g.deltas(gameT0.Add(3 * time.Second))
	if len(ds) != 1 {
		t.Fatalf("deltas %d, want the closed session's final delta", len(ds))
	}
	if !ds[0].Closed || ds[0].Seconds < 1 {
		t.Fatalf("delta %+v", ds[0])
	}
	// The final delta is emitted exactly once.
	if ds := g.deltas(gameT0.Add(time.Minute)); len(ds) != 0 {
		t.Fatalf("final delta repeated: %v", ds)
	}
}

// A session opened by this round's events is not closed by the same
// round's counts snapshot (which may predate the authentication);
// the next round's zero count closes it.
func TestGameSessionSameRoundOpenSurvives(t *testing.T) {
	g := newGameSessions("node1")
	g.observe(map[string]int{"u1#game": 1}, map[string]int{}, true, gameT0)
	if _, ok := g.open["u1#game"]; !ok {
		t.Fatal("session closed by the snapshot of its own opening round")
	}
	g.observe(nil, map[string]int{}, true, gameT0.Add(20*time.Second))
	if _, ok := g.open["u1#game"]; ok {
		t.Fatal("session still open after a zero-count round")
	}
}

// Two parallel connections accrue at twice the rate; calibration
// dropping the count to one halves it again.
func TestGameSessionWeightedAccrual(t *testing.T) {
	g := newGameSessions("node1")
	g.observe(map[string]int{"u1#game": 2}, nil, false, gameT0)
	ds := g.deltas(gameT0.Add(30 * time.Second))
	if len(ds) != 1 || ds[0].Seconds != 60 || ds[0].PeakConns != 2 {
		t.Fatalf("delta %+v", ds)
	}
	g.observe(nil, map[string]int{"u1#game": 1}, true, gameT0.Add(30*time.Second))
	ds = g.deltas(gameT0.Add(60 * time.Second))
	if len(ds) != 1 || ds[0].Seconds != 90 {
		t.Fatalf("delta %+v, want 60 + 30 single-weighted", ds)
	}
}

// A failed counts fetch (countsOK=false) never closes sessions; auth
// events alone keep them accruing at their last known weight.
func TestGameSessionNoCalibrationNoClose(t *testing.T) {
	g := newGameSessions("node1")
	g.observe(map[string]int{"u1#game": 1}, map[string]int{"u1#game": 1}, true, gameT0)
	g.observe(nil, nil, false, gameT0.Add(40*time.Second))
	if _, ok := g.open["u1#game"]; !ok {
		t.Fatal("session closed without calibration evidence")
	}
	ds := g.deltas(gameT0.Add(40 * time.Second))
	if len(ds) != 1 || ds[0].Seconds != 40 || ds[0].Closed {
		t.Fatalf("delta %+v", ds)
	}
}

// After an agent restart the bookkeeper is empty, but connections
// that predate it show up in counts: they open a fresh session under
// a fresh id (the panel closes the old process's rows as agent_lost).
func TestGameSessionCountsOpenAfterRestart(t *testing.T) {
	g1 := newGameSessions("node1")
	g1.observe(map[string]int{"u1#game": 1}, nil, false, gameT0)
	old := g1.deltas(gameT0.Add(10 * time.Second))[0].SessionId

	g2 := newGameSessions("node1")
	g2.observe(nil, map[string]int{"u1#game": 1}, true, gameT0.Add(time.Hour))
	ds := g2.deltas(gameT0.Add(time.Hour + 30*time.Second))
	if len(ds) != 1 {
		t.Fatalf("deltas %d", len(ds))
	}
	if ds[0].SessionId == old {
		t.Fatal("restarted bookkeeper reused the previous process's session id")
	}
	if ds[0].Seconds != 30 {
		t.Fatalf("seconds %d, want accrual from first sight only", ds[0].Seconds)
	}
}

// Non-game identities never open sessions, however they arrive.
func TestGameSessionIgnoresOtherIdentities(t *testing.T) {
	g := newGameSessions("node1")
	g.observe(map[string]int{"u1": 3, "u2#share": 1}, map[string]int{"u1": 3}, true, gameT0)
	if ds := g.deltas(gameT0.Add(time.Minute)); len(ds) != 0 {
		t.Fatalf("deltas %v", ds)
	}
}

// The feature gate predicate: game-time-v1 is advertised exactly
// when the hysteria core is compiled in.
func TestGameTimeGatePredicate(t *testing.T) {
	if gameTimeCorePresent(nil) {
		t.Fatal("no cores: gate open")
	}
	if gameTimeCorePresent([]model.CoreType{model.CoreXray, model.CoreSingbox}) {
		t.Fatal("no hysteria: gate open")
	}
	if !gameTimeCorePresent([]model.CoreType{model.CoreXray, model.CoreHysteria}) {
		t.Fatal("hysteria present: gate closed")
	}
	// This build registers every core, so the real featureSet must
	// carry the flag.
	a := &Agent{}
	found := false
	for _, f := range a.featureSet() {
		if f == model.GameTimeFeature {
			found = true
		}
	}
	if !found {
		t.Fatal("featureSet does not advertise game-time-v1 in a full build")
	}
}
