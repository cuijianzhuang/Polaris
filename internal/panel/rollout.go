package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Staged upgrades: a canary batch first, then the rest a batch at a time.
// Each batch must stay healthy for a soak period before the next starts; a
// node that does not come back healthy in time stops the rollout, and core
// upgrades in the failed batch are rolled back. The leader drives rollouts
// under a lease (like refund jobs), so one survives restarts and failover.

const (
	rolloutLease       = 6 * time.Minute // longer than one batch of agent upgrades
	rolloutNodeTimeout = 10 * time.Minute
	// rolloutRollbackTimeout bounds one rollback_core command; the
	// agent may keep working past it (its sequence is detached), the
	// watch judges the outcome from reported state either way.
	rolloutRollbackTimeout = 4 * time.Minute
	// rolloutRollbackRetry is the minimum spacing between two
	// rollback_core dispatches for the same node: a dispatch whose
	// result was lost (panel restart, dropped connection) is only
	// re-issued once the previous one has had time to finish.
	rolloutRollbackRetry = 2 * time.Minute
)

// Hooks for tests: talking to real agents is not possible there.
var (
	rolloutOnline       = func(s *Server, nodeID string) bool { return s.hub.Online(nodeID) }
	rolloutUpgradeAgent = func(s *Server, ctx context.Context, n *store.Node) error { return s.upgradeAgent(ctx, n) }
	rolloutAgentVersion = func() string { return Version }
	// rolloutRollbackCore issues the agent-side atomic rollback: the
	// agent switches the core back to version, starts it and verifies
	// it locally, so the sequence completes even if this panel
	// disconnects or restarts right after the command lands.
	rolloutRollbackCore = func(s *Server, ctx context.Context, nodeID string, t model.CoreType, version string) error {
		res, err := s.hub.Command(ctx, nodeID, "rollback_core",
			map[string]string{"type": string(t), "version": version}, rolloutRollbackTimeout)
		if err != nil {
			return err
		}
		if res != nil && !res.Ok {
			return errors.New(res.Error)
		}
		return nil
	}
)

type rolloutReq struct {
	Kind          string   `json:"kind"`
	CoreType      string   `json:"coreType"`
	Version       string   `json:"version"`
	NodeIDs       []string `json:"nodeIds"` // empty = every outdated node
	Canary        int      `json:"canary"`
	BatchSize     int      `json:"batchSize"`
	SoakSeconds   int      `json:"soakSeconds"`
	ProbeInbounds bool     `json:"probeInbounds"`
}

// newRollout validates req and stores a running rollout.
func (s *Server) newRollout(req rolloutReq, by string) (*store.UpgradeRollout, error) {
	switch req.Kind {
	case "agent":
		req.Version, req.CoreType = rolloutAgentVersion(), ""
	case "core":
		req.Version = strings.TrimPrefix(strings.TrimSpace(req.Version), "v")
		if req.CoreType == "" || req.Version == "" {
			return nil, errors.New("内核升级需要指定内核类型和版本")
		}
	default:
		return nil, errors.New("kind 应为 agent 或 core")
	}
	if req.Canary <= 0 {
		req.Canary = 1
	}
	if req.BatchSize <= 0 {
		req.BatchSize = 4
	}
	if req.SoakSeconds <= 0 {
		req.SoakSeconds = 60
	}
	req.Canary, req.BatchSize = min(req.Canary, 20), min(req.BatchSize, 20)
	req.SoakSeconds = min(req.SoakSeconds, 3600)
	ids, err := s.rolloutNodes(req)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, errors.New("没有需要升级的节点")
	}
	now := time.Now().UTC()
	r := &store.UpgradeRollout{ID: store.NewID(), Kind: req.Kind, CoreType: req.CoreType, Version: req.Version,
		NodeIDs: store.NewJSON(ids), Canary: req.Canary, BatchSize: req.BatchSize, SoakSeconds: req.SoakSeconds,
		ProbeInbounds: req.ProbeInbounds, State: "running", Batch: store.NewJSON([]string{}),
		Results: store.NewJSON(map[string]store.RolloutNode{}), CreatedBy: by, CreatedAt: now, UpdatedAt: now}
	if err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		// A stable row serializes admission across panel replicas and databases.
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&store.ClusterLease{Name: "rollout-admission"}).Error; err != nil {
			return err
		}
		if err := tx.Exec("UPDATE cluster_leases SET holder = holder WHERE name = ?", "rollout-admission").Error; err != nil {
			return err
		}
		var running int64
		if err := tx.Model(&store.UpgradeRollout{}).Where("state IN ?", []string{"running", "paused", "rolling_back"}).Count(&running).Error; err != nil {
			return err
		}
		if running > 0 {
			return errors.New("已有一个升级任务在进行，请等它完成或取消")
		}
		return tx.Create(r).Error
	}); err != nil {
		return nil, err
	}
	return r, nil
}

// rolloutNodes is the ordered node list: the requested ones that still need
// the upgrade, or every outdated node.
func (s *Server) rolloutNodes(req rolloutReq) ([]string, error) {
	var nodes []store.Node
	q := s.st.DB.Where("revoked = ?", false).Order("name")
	if len(req.NodeIDs) > 0 {
		q = q.Where("id IN ?", req.NodeIDs)
	} else {
		// Fleet-wide selection ("upgrade all", the post-panel-update auto
		// rollout) must not push agent/core upgrades onto user-owned
		// nodes: those are the users' own machines. An admin naming one
		// explicitly above keeps that choice.
		q = q.Where("owner_id = ? OR owner_id IS NULL", "")
	}
	if err := q.Find(&nodes).Error; err != nil {
		return nil, err
	}
	var ids []string
	for _, n := range nodes {
		switch req.Kind {
		case "agent":
			if n.AgentVersion != req.Version {
				ids = append(ids, n.ID)
			}
		case "core":
			var c store.Core
			if s.st.DB.First(&c, "node_id = ? AND type = ?", n.ID, req.CoreType).Error == nil && c.Version != req.Version {
				ids = append(ids, n.ID)
			}
		}
	}
	return ids, nil
}

// kickRollouts starts a rollout pass now instead of on the next tick,
// through the same job guard as the cron entry: a kick that finds a pass
// already running is skipped (that pass, or the next tick at most one
// interval later, picks the work up) instead of starting a second scan
// that only contends for the same DB lease. Kicks also land in the
// polaris_job_* metrics under "rollouts", like cron runs.
func (s *Server) kickRollouts() {
	go s.runJob("rollouts", s.runRollouts)
}

// runRollouts is the leader's tick: claim each running rollout and advance it.
func (s *Server) runRollouts() {
	var rs []store.UpgradeRollout
	now := time.Now().UTC()
	if s.st.DB.Where("state IN ? AND lease_until <= ?", []string{"running", "rolling_back"}, now).Order("created_at").Find(&rs).Error != nil {
		return
	}
	for _, r := range rs {
		if !s.isLeader() {
			return
		}
		token := store.NewID()
		claim := s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ? AND state = ? AND control_version = ? AND lease_until <= ?", r.ID, r.State, r.ControlVersion, now).
			Updates(map[string]any{"lease_token": token, "lease_until": now.Add(rolloutLease)})
		if claim.Error != nil || claim.RowsAffected != 1 {
			continue
		}
		// A different tick may have completed a batch since the initial list.
		// Never execute the stale cursor/results from that list after claiming.
		var claimed store.UpgradeRollout
		if err := s.st.DB.First(&claimed, "id = ? AND lease_token = ?", r.ID, token).Error; err != nil {
			continue
		}
		if claimed.State != r.State || claimed.ControlVersion != r.ControlVersion {
			// An admin action between claiming and reloading must not make this
			// worker treat a paused/canceled task as executable work.
			s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ? AND lease_token = ?", r.ID, token).Updates(map[string]any{"lease_token": "", "lease_until": time.Time{}})
			continue
		}
		r = claimed
		s.stepRollout(&r)
	}
}

// stepRollout advances r by one step and saves it (releasing the lease).
func (s *Server) stepRollout(r *store.UpgradeRollout) {
	original := r.State
	now := time.Now().UTC()
	if r.State == "rolling_back" {
		s.watchRollback(r, now)
	} else if len(r.Batch.V) == 0 {
		s.startBatch(r, now)
	} else {
		s.dispatchBatch(r)
		s.watchBatch(r, now)
	}
	s.watchdogRollout(r, now)
	r.UpdatedAt = time.Now().UTC()
	upd := map[string]any{"cursor": r.Cursor, "batch": r.Batch, "batch_started": r.BatchStarted, "healthy_since": r.HealthySince,
		"results": r.Results, "last_error": truncate(r.LastError, 500), "updated_at": r.UpdatedAt, "lease_until": time.Time{}, "lease_token": "",
		"progress_hash": r.ProgressHash, "progress_at": r.ProgressAt, "watchdog_at": r.WatchdogAt}
	// Persist in-flight observations even after pause/cancel, but never overwrite
	// the administrator's state or a newer worker's lease.
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE upgrade_rollouts SET updated_at = updated_at WHERE id = ? AND lease_token = ?", r.ID, r.LeaseToken).Error; err != nil {
			return err
		}
		var cur store.UpgradeRollout
		if err := tx.First(&cur, "id = ? AND lease_token = ? AND lease_until > ?", r.ID, r.LeaseToken, time.Now().UTC()).Error; err != nil {
			return err
		}
		if cur.ControlVersion == r.ControlVersion && (cur.State == original || (original == "running" && cur.State == "rolling_back")) {
			upd["state"] = r.State
		} else {
			r.State = cur.State
			upd["healthy_since"] = cur.HealthySince
		}
		return tx.Model(&store.UpgradeRollout{}).Where("id = ? AND lease_token = ?", r.ID, r.LeaseToken).Updates(upd).Error
	})
	if err != nil {
		s.log.Warn("save rollout", "id", r.ID, "err", err)
		return
	}
	if r.State != original && (r.State == "done" || r.State == "failed") {
		s.announceRollout(r)
	}
}

// rolloutStallLimit is how long a rollout may show no progress
// before the watchdog steps in: it reconciles the rollout against
// the state nodes actually report once, and if even that produces
// no movement within another limit, fails the rollout outright.
// A stuck rollout otherwise wedges the admission lock and blocks
// every later upgrade (the BWG-HK incident hung in rolling_back
// forever after a panel restart).
var rolloutStallLimit = 15 * time.Minute

// rolloutFingerprint hashes everything that counts as the rollout
// moving: its state, cursor, current batch, soak marker and every
// node's result state.
func rolloutFingerprint(r *store.UpgradeRollout) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%d|%s|", r.State, r.Cursor, strings.Join(r.Batch.V, ","))
	if r.HealthySince != nil {
		b.WriteString(r.HealthySince.Format(time.RFC3339))
	}
	ids := make([]string, 0, len(r.Results.V))
	for id := range r.Results.V {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Fprintf(&b, "|%s=%s", id, r.Results.V[id].State)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// watchdogRollout is the no-progress watchdog, evaluated once per
// step. It maintains the progress fingerprint and acts on a stall:
// first reconcile once; if the rollout still has not moved a full
// limit later, end it as failed (rolling a running core batch back
// first — that transition itself resets the fingerprint, and the
// rollback is covered by the same watchdog). Ending the rollout is
// what releases the admission lock for later upgrades; the terminal
// state is announced through the usual notification path by the
// step that saves it.
func (s *Server) watchdogRollout(r *store.UpgradeRollout, now time.Time) {
	if r.State != "running" && r.State != "rolling_back" {
		return
	}
	fp := rolloutFingerprint(r)
	if r.ProgressHash != fp || r.ProgressAt == nil {
		r.ProgressHash, r.ProgressAt, r.WatchdogAt = fp, &now, nil
		return
	}
	// A batch sitting in its healthy soak is waiting by design (the
	// soak may legitimately run up to an hour), not stalled.
	if r.HealthySince != nil {
		return
	}
	if now.Sub(*r.ProgressAt) <= rolloutStallLimit {
		return
	}
	if r.WatchdogAt == nil {
		t := now
		r.WatchdogAt = &t
		s.log.Warn("rollout watchdog: no progress, reconciling", "id", r.ID, "state", r.State)
		s.reconcileRollout(r)
		return
	}
	if now.Sub(*r.WatchdogAt) <= rolloutStallLimit {
		return
	}
	msg := fmt.Sprintf("任务超过 %d 分钟无进展，看门狗对账后仍无法推进，自动置为失败", int(rolloutStallLimit.Minutes()))
	s.log.Warn("rollout watchdog: failing stalled rollout", "id", r.ID, "state", r.State)
	if r.State == "rolling_back" || r.Kind != "core" {
		s.finishRollout(r, "failed", msg)
	} else {
		s.failRollout(r, msg)
	}
}

// reconcileRollout drives one unfinished rollout toward the state
// its nodes actually report, repairing the drift a lost command
// leaves behind: for a core rollback in flight, the node's desired
// version must be the rollback target — if a panel restart swallowed
// the original setCoreVersion, re-issue it here. The regular step
// that follows re-issues the agent-side rollback command and judges
// completion from reported state, so reconciliation only has to fix
// the panel-side record, not finish the job itself.
func (s *Server) reconcileRollout(r *store.UpgradeRollout) {
	if r.Kind == "core" && r.State == "rolling_back" {
		for _, id := range r.Batch.V {
			res := r.Results.V[id]
			if res.Prev == "" || (res.State != "rolling_back" && res.State != "rollback_pending") {
				continue
			}
			var c store.Core
			if err := s.st.DB.First(&c, "node_id = ? AND type = ?", id, r.CoreType).Error; err != nil {
				continue
			}
			if c.Version != res.Prev {
				if _, _, err := s.setCoreVersion(id, model.CoreType(r.CoreType), res.Prev, false); err != nil {
					s.log.Warn("rollout reconcile: restore rollback target", "rollout", r.ID, "node", id, "err", err)
				}
			}
		}
	}
	s.log.Info("rollout reconciled", "id", r.ID, "kind", r.Kind, "state", r.State)
}

// reconcileRollouts runs when this panel becomes leader (at the
// latest, right after a restart): every unfinished rollout is
// reconciled against reported node state and the driver is kicked,
// instead of the task waiting indefinitely for reports that may
// never arrive.
func (s *Server) reconcileRollouts() {
	var rs []store.UpgradeRollout
	if err := s.st.DB.Where("state IN ?", []string{"running", "rolling_back"}).Order("created_at").Find(&rs).Error; err != nil {
		s.log.Warn("rollout reconcile scan", "err", err)
		return
	}
	for i := range rs {
		s.reconcileRollout(&rs[i])
	}
	if len(rs) > 0 {
		s.kickRollouts()
	}
}

func (s *Server) rolloutActive(r *store.UpgradeRollout) bool {
	var count int64
	return s.isLeader() && s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ? AND state = ? AND control_version = ? AND lease_token = ? AND lease_until > ?", r.ID, r.State, r.ControlVersion, r.LeaseToken, time.Now().UTC()).Count(&count).Error == nil && count == 1
}

func (s *Server) checkpointRollout(r *store.UpgradeRollout) bool {
	res := s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ? AND state = ? AND control_version = ? AND lease_token = ? AND lease_until > ?", r.ID, r.State, r.ControlVersion, r.LeaseToken, time.Now().UTC()).Updates(map[string]any{"cursor": r.Cursor, "batch": r.Batch, "batch_started": r.BatchStarted, "results": r.Results, "updated_at": time.Now().UTC()})
	return res.Error == nil && res.RowsAffected == 1
}

func (s *Server) rolloutResult(r *store.UpgradeRollout, nodeID, state, msg, prev string) {
	if r.Results.V == nil {
		r.Results.V = map[string]store.RolloutNode{}
	}
	cur := r.Results.V[nodeID]
	if prev == "" {
		prev = cur.Prev
	}
	r.Results.V[nodeID] = store.RolloutNode{State: state, Error: truncate(msg, 300), Prev: prev, At: time.Now()}
}

// startBatch upgrades the next batch (the canary first).
func (s *Server) startBatch(r *store.UpgradeRollout, now time.Time) {
	// Only persisted, observed successes satisfy the canary gate. Advancing
	// past unavailable nodes (including on a previous worker) does not.
	verified := 0
	for _, res := range r.Results.V {
		if res.State == "ok" {
			verified++
		}
	}
	canary := verified < r.Canary
	size := r.BatchSize
	if canary {
		size = r.Canary - verified
	}
	if r.Cursor >= len(r.NodeIDs.V) {
		if canary && verified == 0 {
			r.Cursor = 0 // retry skipped nodes from a pre-fix worker
		} else {
			s.finishRollout(r, "done", "")
			return
		}
	}
	limit := min(r.Cursor+size, len(r.NodeIDs.V))
	if canary {
		limit = len(r.NodeIDs.V) // fill the canary from available nodes
	}
	end := r.Cursor
	var batch []string
	for end < limit && len(batch) < size {
		id := r.NodeIDs.V[end]
		end++
		var n store.Node
		if s.st.DB.First(&n, "id = ?", id).Error != nil || n.Revoked {
			s.rolloutResult(r, id, "skipped", "节点已删除或撤销", "")
			continue
		}
		if !rolloutOnline(s, id) {
			s.rolloutResult(r, id, "skipped", "节点不在线", "")
			continue
		}
		prev := ""
		if r.Kind == "core" {
			var c store.Core
			if err := s.st.DB.First(&c, "node_id = ? AND type = ?", id, r.CoreType).Error; err != nil {
				s.rolloutResult(r, id, "failed", "读取内核失败", "")
				batch = append(batch, id)
				continue
			}
			prev = orDefault(c.RunningVersion, c.Version)
		}
		s.rolloutResult(r, id, "queued", "", prev)
		batch = append(batch, id)
	}
	if canary && len(batch) == 0 {
		// Keep the cursor so an explicit resume can retry recovered nodes.
		r.State, r.LastError = "paused", "没有可用节点完成灰度验证，请检查节点状态后恢复任务"
		r.BatchStarted, r.HealthySince = nil, nil
		return
	}
	r.LastError = ""
	r.Cursor = end
	r.Batch, r.BatchStarted, r.HealthySince = store.NewJSON(batch), &now, nil
	// Save the original versions and batch BEFORE any remote side effect.
	if !s.checkpointRollout(r) {
		return
	}
	s.dispatchBatch(r)
}

// rolloutOutcome is one finished upgrade dispatch. Dispatches run in the
// background: an agent restarts mid-command, so a result can take minutes,
// and waiting for it inside the step starved the health watch — a node
// already reporting the target version still showed "queued" and the
// batch could not finish. The step now launches dispatches, collects the
// ones that have landed, and returns; the health watch judges the batch
// by what nodes report (the dispatched-and-observe design), and a late
// hard error still fails the node on the tick that collects it.
type rolloutOutcome struct {
	id, prev string
	err      error
}

// rolloutDispatchGrace bounds how long a step waits for dispatches that
// finish quickly (a node already on the target version answers at once),
// so simple batches still complete in one step.
const rolloutDispatchGrace = 15 * time.Second

func (s *Server) flightFor(rolloutID, nodeID string) (chan rolloutOutcome, bool) {
	s.rolloutMu.Lock()
	defer s.rolloutMu.Unlock()
	ch, ok := s.rolloutFlights[rolloutID+"/"+nodeID]
	return ch, ok
}

func (s *Server) addFlight(rolloutID, nodeID string) chan rolloutOutcome {
	s.rolloutMu.Lock()
	defer s.rolloutMu.Unlock()
	if s.rolloutFlights == nil {
		s.rolloutFlights = map[string]chan rolloutOutcome{}
	}
	ch := make(chan rolloutOutcome, 1)
	s.rolloutFlights[rolloutID+"/"+nodeID] = ch
	return ch
}

func (s *Server) dropFlight(rolloutID, nodeID string) {
	s.rolloutMu.Lock()
	defer s.rolloutMu.Unlock()
	delete(s.rolloutFlights, rolloutID+"/"+nodeID)
}

// rollbackFlightAt returns when a rollback_core command was last
// dispatched for this rollout/node. The registry is in-memory on
// purpose: after a panel restart it is empty, which is exactly what
// makes watchRollback re-issue a rollback whose first dispatch was
// lost with the old process.
func (s *Server) rollbackFlightAt(rolloutID, nodeID string) (time.Time, bool) {
	s.rolloutMu.Lock()
	defer s.rolloutMu.Unlock()
	at, ok := s.rolloutRollbacks[rolloutID+"/"+nodeID]
	return at, ok
}

func (s *Server) noteRollbackFlight(rolloutID, nodeID string) {
	s.rolloutMu.Lock()
	defer s.rolloutMu.Unlock()
	if s.rolloutRollbacks == nil {
		s.rolloutRollbacks = map[string]time.Time{}
	}
	s.rolloutRollbacks[rolloutID+"/"+nodeID] = time.Now()
}

func (s *Server) dropRollbackFlights(r *store.UpgradeRollout) {
	s.rolloutMu.Lock()
	defer s.rolloutMu.Unlock()
	for _, id := range r.NodeIDs.V {
		delete(s.rolloutRollbacks, r.ID+"/"+id)
	}
}

// issueRollback dispatches the agent-side atomic rollback for one
// node in the background. The result is deliberately not awaited:
// the agent finishes the sequence on its own (even if this panel
// restarts mid-flight) and the watch judges the outcome from the
// core state the node reports afterwards.
func (s *Server) issueRollback(r *store.UpgradeRollout, nodeID, prev string) {
	s.noteRollbackFlight(r.ID, nodeID)
	go func() {
		ctx, cancel := context.WithTimeout(s.ctxBG(), rolloutRollbackTimeout+time.Minute)
		defer cancel()
		if err := rolloutRollbackCore(s, ctx, nodeID, model.CoreType(r.CoreType), prev); err != nil {
			s.log.Warn("rollout rollback command", "rollout", r.ID, "node", nodeID, "err", err)
		}
	}()
}

// collectRolloutOutcomes records any finished dispatches for r's batch.
// It reports whether any dispatch is still in flight.
func (s *Server) collectRolloutOutcomes(r *store.UpgradeRollout) bool {
	pending := false
	for _, id := range r.Batch.V {
		ch, ok := s.flightFor(r.ID, id)
		if !ok {
			continue
		}
		select {
		case out := <-ch:
			s.dropFlight(r.ID, id)
			// A late outcome must not overwrite a verdict the health
			// watch already reached for this node.
			if r.Results.V[out.id].State != "queued" {
				continue
			}
			state, msg := "upgrading", ""
			if out.err != nil {
				state, msg = "failed", out.err.Error()
			}
			s.rolloutResult(r, out.id, state, msg, out.prev)
			s.checkpointRollout(r)
		default:
			pending = true
		}
	}
	return pending
}

func (s *Server) dispatchBatch(r *store.UpgradeRollout) {
	if !s.rolloutActive(r) {
		return
	}
	s.collectRolloutOutcomes(r)
	for _, id := range r.Batch.V {
		if r.Results.V[id].State != "queued" {
			continue
		}
		if _, flying := s.flightFor(r.ID, id); flying {
			continue // an earlier step already dispatched this node
		}
		var n store.Node
		if err := s.st.DB.First(&n, "id = ?", id).Error; err != nil {
			s.rolloutResult(r, id, "failed", "读取节点失败", "")
			continue
		}
		ch := s.addFlight(r.ID, id)
		// The persisted result stays "queued" until the outcome lands:
		// startBatch already checkpointed the batch and the queued
		// intent before any remote side effect, and a command must
		// never be issued against a node whose stored state says
		// otherwise. The flight registry is what stops a later step
		// from dispatching the same node twice.
		go func(n store.Node, prev string, ch chan rolloutOutcome) {
			ctx, cancel := context.WithTimeout(s.ctxBG(), 4*time.Minute)
			defer cancel()
			if r.Kind == "agent" && n.AgentVersion == r.Version {
				ch <- rolloutOutcome{id: n.ID, prev: prev}
				return
			}
			_, err := s.upgradeOne(ctx, r, &n)
			ch <- rolloutOutcome{id: n.ID, prev: prev, err: err}
		}(n, r.Results.V[id].Prev, ch)
	}
	// Give fast dispatches a brief chance to land in this same step.
	deadline := time.Now().Add(rolloutDispatchGrace)
	for s.collectRolloutOutcomes(r) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	for _, id := range r.Batch.V {
		if res := r.Results.V[id]; res.State == "failed" {
			if s.rolloutActive(r) {
				s.failRollout(r, fmt.Sprintf("节点 %s 升级失败：%s", s.nodeName(id), res.Error))
			}
			return
		}
	}
}

// upgradeOne starts the upgrade of one node; prev is the core version it
// ran before (for rollback).
func (s *Server) upgradeOne(ctx context.Context, r *store.UpgradeRollout, n *store.Node) (prev string, err error) {
	if r.Kind == "agent" {
		err := rolloutUpgradeAgent(s, ctx, n)
		if errors.Is(err, errUpgradeDispatched) {
			// The command landed but the agent did not answer in time —
			// it may be mid-download or already restarting into the new
			// binary. Do not fail the node (and with it the rollout):
			// the health watch judges by the version it reports back.
			return "", nil
		}
		return "", err
	}
	var c store.Core
	if err := s.st.DB.First(&c, "node_id = ? AND type = ?", n.ID, r.CoreType).Error; err != nil {
		return "", errors.New("节点上没有这个内核")
	}
	prev = orDefault(c.RunningVersion, c.Version)
	if _, _, err := s.setCoreVersion(n.ID, model.CoreType(r.CoreType), r.Version, false); err != nil {
		return prev, err
	}
	return prev, nil
}

// watchBatch waits for the batch to be healthy for the soak period.
func (s *Server) watchBatch(r *store.UpgradeRollout, now time.Time) {
	if r.State != "running" || !s.rolloutActive(r) {
		return
	}
	healthy := true
	for _, id := range r.Batch.V {
		ok, reason, fatal := s.rolloutNodeHealthy(r, id)
		if fatal {
			s.rolloutResult(r, id, "failed", reason, "")
			s.failRollout(r, fmt.Sprintf("节点 %s 升级后异常：%s", s.nodeName(id), reason))
			return
		}
		if !ok {
			healthy = false
			if r.BatchStarted != nil && now.Sub(*r.BatchStarted) > rolloutNodeTimeout {
				s.rolloutResult(r, id, "failed", "超时未恢复正常："+reason, "")
				s.failRollout(r, fmt.Sprintf("节点 %s 在 %d 分钟内没有恢复正常：%s", s.nodeName(id), int(rolloutNodeTimeout.Minutes()), reason))
				return
			}
		}
	}
	if !healthy {
		r.HealthySince = nil
		return
	}
	// The soak confirms a batch stays healthy before the next one starts.
	// The last batch has no successor, so waiting out its soak only delays
	// "done": finish as soon as it is healthy once.
	soak := time.Duration(r.SoakSeconds) * time.Second
	if r.Cursor >= len(r.NodeIDs.V) {
		soak = 0
	}
	if r.HealthySince == nil {
		r.HealthySince = &now
		if soak > 0 {
			return
		}
	}
	if now.Sub(*r.HealthySince) < soak {
		return
	}
	for _, id := range r.Batch.V {
		s.rolloutResult(r, id, "ok", "", "")
	}
	r.Batch, r.BatchStarted, r.HealthySince = store.NewJSON([]string{}), nil, nil
	if r.Cursor >= len(r.NodeIDs.V) {
		s.finishRollout(r, "done", "")
	}
}

// rolloutNodeHealthy reports whether a node runs the target version and
// serves; fatal means it will not get there by waiting (the agent reverted
// a core that failed to start).
func (s *Server) rolloutNodeHealthy(r *store.UpgradeRollout, nodeID string) (ok bool, reason string, fatal bool) {
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", nodeID).Error; err != nil {
		return false, "节点已删除", true
	}
	if !rolloutOnline(s, nodeID) {
		return false, "节点离线", false
	}
	switch r.Kind {
	case "agent":
		if n.AgentVersion == r.Version+"-trial" {
			// The candidate is up but has not confirmed locally, so the
			// supervisor has not promoted it yet; say that instead of
			// reporting a plain version mismatch.
			return false, "新版试运行尚未确认", false
		}
		if n.AgentVersion != r.Version {
			return false, "Agent 仍是 " + orDefault(n.AgentVersion, "旧版本"), false
		}
	case "core":
		var c store.Core
		if err := s.st.DB.First(&c, "node_id = ? AND type = ?", nodeID, r.CoreType).Error; err != nil {
			return false, "内核已删除", true
		}
		if c.Version != r.Version {
			// revertFailedUpgrades set it back: the new version did not start.
			return false, orDefault(c.Error, "新版本启动失败，节点已退回 "+c.Version), true
		}
		if c.RunningVersion != r.Version || c.Status != "running" {
			return false, fmt.Sprintf("内核 %s（%s）", orDefault(c.RunningVersion, "未运行"), orDefault(c.Status, "?")), false
		}
	}
	if n.AppliedRev < n.DesiredRev {
		return false, "配置尚未下发完成", false
	}
	if n.Status == "error" {
		return false, orDefault(n.LastError, "配置下发失败"), false
	}
	if r.ProbeInbounds {
		var ins []store.Inbound
		s.st.DB.Where("node_id = ? AND enabled = ?", nodeID, true).Find(&ins)
		for _, in := range ins {
			for _, t := range s.probeTargets(in.ID) {
				if h := s.probeAndRecord(t); !h.OK {
					return false, "入站 " + in.Tag + " 探测失败：" + h.Error, false
				}
			}
		}
	}
	return true, "", false
}

// failRollout stops r; core upgrades of the current batch are rolled back.
func (s *Server) failRollout(r *store.UpgradeRollout, msg string) {
	if !s.rolloutActive(r) {
		return
	}
	if r.Kind != "core" {
		s.finishRollout(r, "failed", msg)
		return
	}
	now := time.Now().UTC()
	r.LastError = msg
	for _, id := range r.Batch.V {
		res := r.Results.V[id]
		if res.Prev != "" && res.Prev != r.Version {
			s.rolloutResult(r, id, "rollback_pending", res.Error, "")
		}
	}
	// The rollback intent survives a panel restart before commands are sent.
	changed := s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ? AND state = ? AND control_version = ? AND lease_token = ? AND lease_until > ?", r.ID, "running", r.ControlVersion, r.LeaseToken, now).
		Updates(map[string]any{"state": "rolling_back", "results": r.Results, "last_error": truncate(msg, 500), "batch_started": now, "healthy_since": nil})
	if changed.Error != nil || changed.RowsAffected != 1 {
		return
	}
	r.State, r.BatchStarted, r.HealthySince = "rolling_back", &now, nil
	for _, id := range r.Batch.V {
		s.dropFlight(r.ID, id)
	}
	s.watchRollback(r, now)
}

func (s *Server) watchRollback(r *store.UpgradeRollout, now time.Time) {
	if !s.rolloutActive(r) {
		return
	}
	pending, failed := false, false
	for _, id := range r.Batch.V {
		res := r.Results.V[id]
		if res.State == "rollback_pending" {
			if !s.rolloutActive(r) {
				return
			}
			if _, _, err := s.setCoreVersion(id, model.CoreType(r.CoreType), res.Prev, false); err != nil {
				s.rolloutResult(r, id, "rollback_failed", "回滚请求失败，需人工检查", "")
			} else {
				s.rolloutResult(r, id, "rolling_back", res.Error, "")
				// Hand the agent the atomic sequence (switch back,
				// start, self-check) instead of relying on the spec
				// push alone: it runs to completion on the node even
				// if this panel restarts a minute from now.
				s.issueRollback(r, id, res.Prev)
			}
			s.checkpointRollout(r)
			res = r.Results.V[id]
		}
		if res.State == "rolling_back" {
			// Check the observed version, applied revision and optional inbound probe.
			check := *r
			check.Version = res.Prev
			ok, reason, _ := s.rolloutNodeHealthy(&check, id)
			if ok {
				s.rolloutResult(r, id, "rolled_back", res.Error, "")
			} else if r.BatchStarted != nil && now.Sub(*r.BatchStarted) > rolloutNodeTimeout {
				s.rolloutResult(r, id, "rollback_failed", "回滚超时："+reason, "")
			} else {
				pending = true
				// A dispatch can be lost with a panel restart (the
				// registry above is empty again) or dropped with the
				// connection. The command is idempotent on the agent,
				// so re-issue it once the previous dispatch has had
				// time to finish instead of waiting for a timeout
				// that only marks the node failed.
				if at, flying := s.rollbackFlightAt(r.ID, id); !flying || now.Sub(at) > rolloutRollbackRetry {
					s.issueRollback(r, id, res.Prev)
				}
			}
		}
		if r.Results.V[id].State == "rollback_failed" {
			failed = true
		}
	}
	if pending {
		return
	}
	msg := r.LastError
	if failed {
		msg += "；部分节点回滚未确认，请人工检查"
	} else {
		msg += "；本批回滚已由节点运行状态确认"
	}
	s.finishRollout(r, "failed", msg)
}

func (s *Server) finishRollout(r *store.UpgradeRollout, state, msg string) {
	r.State, r.LastError = state, msg
	r.Batch, r.BatchStarted, r.HealthySince = store.NewJSON([]string{}), nil, nil
	for _, id := range r.NodeIDs.V {
		s.dropFlight(r.ID, id)
	}
	s.dropRollbackFlights(r)
}

func (s *Server) announceRollout(r *store.UpgradeRollout) {
	state, msg := r.State, r.LastError
	what := "Agent"
	if r.Kind == "core" {
		what = r.CoreType
	}
	ok, skipped := 0, 0
	for _, res := range r.Results.V {
		switch res.State {
		case "ok":
			ok++
		case "skipped":
			skipped++
		}
	}
	switch state {
	case "done":
		text := fmt.Sprintf("✅ 小批升级完成：%s → %s，成功 %d 个节点", what, r.Version, ok)
		if skipped > 0 {
			text += fmt.Sprintf("，跳过 %d 个（离线或已删除）", skipped)
		}
		s.notify(Event{Kind: "rollout", Text: text})
	case "failed":
		s.notify(Event{Kind: "rollout", Text: fmt.Sprintf("⛔ 小批升级已停止：%s → %s（已成功 %d 个）\n%s", what, r.Version, ok, msg)})
	}
	s.audit("system", "rollout."+state, what+" "+r.Version, msg, "")
}

func (s *Server) nodeName(id string) string {
	var n store.Node
	if s.st.DB.Select("name").First(&n, "id = ?", id).Error != nil {
		return id
	}
	return n.Name
}

// --- API ---

func (s *Server) listRollouts(c *gin.Context) {
	var rs []store.UpgradeRollout
	s.st.DB.Order("created_at desc").Limit(20).Find(&rs)
	c.JSON(http.StatusOK, gin.H{"items": rs})
}

func (s *Server) getRollout(c *gin.Context) {
	var r store.UpgradeRollout
	if err := s.st.DB.First(&r, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, r)
}

func (s *Server) createRollout(c *gin.Context) {
	var req rolloutReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	r, err := s.newRollout(req, c.GetString("admin"))
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "rollout.create", r.Kind+" "+r.CoreType+" "+r.Version, fmt.Sprintf("%d 个节点，首批 %d，每批 %d", len(r.NodeIDs.V), r.Canary, r.BatchSize))
	s.kickRollouts() // start now rather than on the next tick
	c.JSON(http.StatusOK, r)
}

// rolloutAction: pause / resume / cancel.
func (s *Server) rolloutAction(c *gin.Context) {
	from, to := map[string][]string{"pause": {"running"}, "resume": {"paused"}, "cancel": {"running", "paused"}}, map[string]string{"pause": "paused", "resume": "running", "cancel": "canceled"}
	act := c.Param("action")
	if from[act] == nil {
		notFound(c)
		return
	}
	upd := map[string]any{"state": to[act], "updated_at": time.Now().UTC(), "control_version": gorm.Expr("control_version + 1")}
	if act == "resume" {
		upd["healthy_since"] = nil // soak again from the start
	}
	res := s.st.DB.Model(&store.UpgradeRollout{}).Where("id = ? AND state IN ?", c.Param("id"), from[act]).Updates(upd)
	if res.Error != nil {
		serverError(c, res.Error)
		return
	}
	if res.RowsAffected == 0 {
		badRequest(c, errors.New("任务当前状态不允许这个操作"))
		return
	}
	s.auditCtx(c, "rollout."+act, c.Param("id"), "")
	if act == "resume" {
		s.kickRollouts()
	}
	c.Status(http.StatusNoContent)
}

// startAgentRollout is used after a panel self-update: agents follow in
// stages instead of all at once.
func (s *Server) startAgentRollout(by string) (*store.UpgradeRollout, error) {
	return s.newRollout(rolloutReq{Kind: "agent", Canary: atoiDefault(s.st.GetSetting("update_canary", "1"), 1)}, by)
}
