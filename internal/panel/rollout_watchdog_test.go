package panel

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// rollbackHookStub replaces the agent-side rollback command. In
// "lost" mode it records the dispatch but the agent never acts (the
// command died with a panel restart); in effective mode it plays the
// agent completing the sequence: the core ends up running prev.
type rollbackHookStub struct {
	mu        sync.Mutex
	calls     map[string]int
	effective bool
}

func (h *rollbackHookStub) install(t *testing.T, s *Server) {
	t.Helper()
	h.calls = map[string]int{}
	old := rolloutRollbackCore
	rolloutRollbackCore = func(_ *Server, _ context.Context, nodeID string, _ model.CoreType, version string) error {
		h.mu.Lock()
		h.calls[nodeID]++
		eff := h.effective
		h.mu.Unlock()
		if eff {
			s.st.DB.Model(&store.Core{}).Where("node_id = ?", nodeID).
				Updates(map[string]any{"running_version": version, "status": "running"})
		}
		return nil
	}
	t.Cleanup(func() { rolloutRollbackCore = old })
}

func (h *rollbackHookStub) count(nodeID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[nodeID]
}

func (h *rollbackHookStub) setEffective(v bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.effective = v
}

func waitForT(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A panel restart mid-rollback loses the original command: the
// desired version on the node record drifted back to the upgrade
// target, and nothing re-issues anything. Startup reconciliation
// must repair the desired version from the persisted rollback
// intent, after which the normal watch confirms the rollback from
// reported state and closes the rollout.
func TestRolloutReconcileAfterRestart(t *testing.T) {
	s := newTestServer(t)
	ids := rolloutNodesFixture(t, s, 1)
	(&fakeFleet{}).install(t, s)
	id := ids[0]
	// The node still runs the bad version, and its desired version
	// points at it too: the rollback's setCoreVersion was lost.
	s.st.DB.Create(&store.Core{ID: "c-" + id, NodeID: id, Type: model.CoreXray,
		Version: "26.3.27", RunningVersion: "26.3.27", Status: "running"})
	started := time.Now().UTC().Add(-time.Minute)
	r := &store.UpgradeRollout{ID: store.NewID(), Kind: "core", CoreType: string(model.CoreXray),
		Version: "26.3.27", NodeIDs: store.NewJSON(ids), Canary: 1, BatchSize: 1, State: "rolling_back",
		Batch: store.NewJSON(ids), BatchStarted: &started,
		Results: store.NewJSON(map[string]store.RolloutNode{
			id: {State: "rolling_back", Prev: "26.1.1", At: started},
		}),
		CreatedBy: "admin", CreatedAt: started, UpdatedAt: started}
	if err := s.st.DB.Create(r).Error; err != nil {
		t.Fatal(err)
	}

	s.reconcileRollouts()

	var c store.Core
	s.st.DB.First(&c, "node_id = ?", id)
	if c.Version != "26.1.1" {
		t.Fatalf("desired version after reconcile = %s, want the rollback target 26.1.1", c.Version)
	}

	// The agent finishes the sequence and reports the old version
	// running (setCoreVersion left the core "installing"; the
	// agent's status report is what flips it back). Ticks keep
	// coming in production; step until the watch closes the rollout
	// (the reconcile above already kicked one asynchronous pass that
	// may hold the lease for the first tick).
	s.st.DB.Model(&store.Core{}).Where("node_id = ?", id).
		Updates(map[string]any{"running_version": "26.1.1", "status": "running"})
	s.st.DB.Model(&store.Node{}).Where("id = ?", id).Update("applied_rev", 999)
	var cur store.UpgradeRollout
	waitForT(t, "rollout to close", func() bool {
		cur = stepRolloutT(t, s, r.ID)
		return cur.State == "failed"
	})
	if cur.Results.V[id].State != "rolled_back" {
		t.Fatalf("reconciled rollout did not close: state=%s result=%+v", cur.State, cur.Results.V[id])
	}
}

// The rollback command itself is re-issued when the previous
// dispatch is gone: after a panel restart the in-flight registry is
// empty, so the next watch tick dispatches rollback_core again (the
// agent treats it idempotently) and the rollout completes.
func TestRolloutRollbackCommandReissuedAfterRestart(t *testing.T) {
	s := newTestServer(t)
	ids := rolloutNodesFixture(t, s, 3)
	for _, id := range ids {
		s.st.DB.Create(&store.Core{ID: "c-" + id, NodeID: id, Type: model.CoreXray, Version: "26.1.1", RunningVersion: "26.1.1", Status: "running"})
	}
	(&fakeFleet{}).install(t, s)
	hook := &rollbackHookStub{} // lost mode: dispatches land nowhere
	hook.install(t, s)
	r, err := s.newRollout(rolloutReq{Kind: "core", CoreType: string(model.CoreXray), Version: "26.3.27", Canary: 2, BatchSize: 2}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		s.st.DB.Model(&store.Node{}).Where("id = ?", id).Update("applied_rev", 999)
	}
	stepRolloutT(t, s, r.ID)
	// Node 0 runs the new version; node 1's agent reverted it.
	s.st.DB.Model(&store.Core{}).Where("node_id = ?", ids[0]).Update("running_version", "26.3.27")
	s.st.DB.Model(&store.Core{}).Where("node_id = ?", ids[1]).Updates(map[string]any{"version": "26.1.1", "error": "boom"})
	cur := stepRolloutT(t, s, r.ID)
	if cur.State != "rolling_back" {
		t.Fatalf("state %s, want rolling_back", cur.State)
	}
	waitForT(t, "first rollback dispatch", func() bool { return hook.count(ids[0]) >= 1 })

	// The panel restarts: the in-flight registry is gone, the node
	// still runs the bad version. The next tick must re-dispatch.
	s.rolloutMu.Lock()
	s.rolloutRollbacks = nil
	s.rolloutMu.Unlock()
	hook.setEffective(true)
	before := hook.count(ids[0])
	stepRolloutT(t, s, r.ID)
	waitForT(t, "rollback re-dispatch", func() bool { return hook.count(ids[0]) > before })

	// Confirmation lands on a later tick once the re-dispatched
	// command's result is observed (slower on PostgreSQL); step
	// until the watch closes the rollout, as production ticks do.
	waitForT(t, "rollback confirmation", func() bool {
		cur = stepRolloutT(t, s, r.ID)
		return cur.State == "failed"
	})
	if cur.Results.V[ids[0]].State != "rolled_back" {
		t.Fatalf("rollback not confirmed after re-dispatch: state=%s result=%+v", cur.State, cur.Results.V[ids[0]])
	}
}

// A rollout that makes no progress is reconciled once by the
// watchdog, then failed outright — and failing it releases the
// admission lock so the next upgrade is no longer blocked.
func TestRolloutWatchdogFailsStalledAndReleasesLock(t *testing.T) {
	s := newTestServer(t)
	ids := rolloutNodesFixture(t, s, 1)
	fleet := &fakeFleet{stuck: ids[0]} // never reports the new version
	fleet.install(t, s)
	r, err := s.newRollout(rolloutReq{Kind: "agent", Version: "2.0.0", Canary: 1, BatchSize: 1}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	// The admission lock is held while the rollout is active.
	if _, err := s.newRollout(rolloutReq{Kind: "agent", Version: "2.0.1", Canary: 1, BatchSize: 1}, "admin"); err == nil {
		t.Fatal("second rollout admitted while the first is active")
	}
	cur := stepRolloutT(t, s, r.ID) // dispatch lands, node stays on the old version
	if cur.State != "running" {
		t.Fatalf("state %s, want running", cur.State)
	}

	// Age the progress marker past the stall limit: the next step
	// reconciles (watchdog stamp set) but keeps the rollout alive.
	stale := time.Now().UTC().Add(-rolloutStallLimit - time.Minute)
	s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ?", r.ID).
		Updates(map[string]any{"progress_hash": rolloutFingerprint(&cur), "progress_at": stale, "watchdog_at": nil})
	cur = stepRolloutT(t, s, r.ID)
	if cur.State != "running" || cur.WatchdogAt == nil {
		t.Fatalf("first stall should reconcile only: state=%s watchdog=%v", cur.State, cur.WatchdogAt)
	}

	// Another full limit with still no progress: the watchdog fails
	// the rollout (terminal state, announced by the step) and the
	// admission lock is released.
	s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ?", r.ID).
		Update("watchdog_at", time.Now().UTC().Add(-rolloutStallLimit-time.Minute))
	cur = stepRolloutT(t, s, r.ID)
	if cur.State != "failed" || !strings.Contains(cur.LastError, "无进展") {
		t.Fatalf("stalled rollout not failed by watchdog: state=%s err=%q", cur.State, cur.LastError)
	}
	if _, err := s.newRollout(rolloutReq{Kind: "agent", Version: "2.0.1", Canary: 1, BatchSize: 1}, "admin"); err != nil {
		t.Fatalf("rollout after watchdog failure still blocked: %v", err)
	}
}
