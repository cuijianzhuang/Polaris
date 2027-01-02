package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"connectrpc.com/connect"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// --- traffic ---

func (a *Agent) queuePath() string { return filepath.Join(a.idDir(), "traffic-queue.json") }

// trafficQueue is the on-disk form of the traffic queue. Older agents
// wrote a bare array of batches.
type trafficQueue struct {
	Epoch   string                    `json:"epoch"`
	NextSeq uint64                    `json:"nextSeq"`
	Batches []*polarisv1.TrafficBatch `json:"batches"`
}

func (a *Agent) loadQueue() error {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	a.queue, a.epoch, a.nextSeq = nil, "", 0
	b, err := os.ReadFile(a.queuePath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		var q trafficQueue
		if json.Unmarshal(b, &q) == nil && q.Epoch != "" && q.NextSeq > 0 {
			a.queue, a.epoch, a.nextSeq = q.Batches, q.Epoch, q.NextSeq
			for _, batch := range a.queue {
				if batch == nil || (batch.Epoch == a.epoch && batch.Seq >= a.nextSeq) {
					return errors.New("invalid traffic queue sequence")
				}
			}
		} else {
			var old []*polarisv1.TrafficBatch
			if err := json.Unmarshal(b, &old); err != nil {
				return fmt.Errorf("invalid traffic queue: %w", err)
			}
			for _, batch := range old {
				if batch == nil || batch.Seq != 0 || batch.Epoch != "" {
					return errors.New("invalid legacy traffic queue")
				}
			}
			a.queue = old
		}
	}
	if a.epoch == "" {
		a.epoch, a.nextSeq = store.NewID(), 1
		return a.saveQueue()
	}
	return nil
}

// saveQueue requires queueMu. Failed writes keep the batch and sequence in
// memory, stop uploads, and are retried before the next regular collection.
func (a *Agent) saveQueue() error {
	a.queueDirty = true
	b, err := json.Marshal(trafficQueue{Epoch: a.epoch, NextSeq: a.nextSeq, Batches: a.queue})
	if err == nil {
		err = core.AtomicWriteDurable(a.queuePath(), b, 0o600)
	}
	if err != nil {
		if a.log != nil && time.Since(a.queueWarnAt) >= time.Minute {
			a.log.Error("cannot persist traffic queue; uploads and periodic collection paused; unpersisted traffic is at risk on restart", "err", err, "batches", len(a.queue))
			a.queueWarnAt = time.Now()
		}
		return err
	}
	if !a.queueWarnAt.IsZero() && a.log != nil {
		a.log.Info("traffic queue persistence recovered")
		a.queueWarnAt = time.Time{}
	}
	a.queueDirty = false
	return nil
}

func (a *Agent) retryQueue() bool {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	return !a.queueDirty || a.saveQueue() == nil
}

// trafficLoop collects every interval and uploads; batches survive restarts
// and panel outages on disk until the panel acknowledges them.
func (a *Agent) trafficLoop(ctx context.Context) {
	t := time.NewTicker(a.cfg.Traffic)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.collect(ctx)
			a.flushTraffic(ctx)
		}
	}
}

func (a *Agent) collect(ctx context.Context) {
	if !a.retryQueue() {
		return
	}
	a.applyMu.Lock()
	ms := make([]*managed, 0, len(a.cores))
	for _, m := range a.cores {
		ms = append(ms, m)
	}
	a.collectFrom(ctx, ms...)
	a.applyMu.Unlock()
}

// collectFrom reads and queues the counters of some cores. Called with
// applyMu held, also right before a core is stopped or reloaded: counters
// live in core memory and would otherwise be lost.
func (a *Agent) collectFrom(ctx context.Context, ms ...*managed) {
	var all [][]model.TrafficDelta
	for _, m := range ms {
		ds, err := m.adapter.CollectTraffic(ctx)
		now := time.Now().UTC()
		m.meterMu.Lock()
		m.meter.LastAttempt = &now
		if err == nil {
			m.meter.LastSuccess = &now
			m.meter.Mode = "kernel_counter"
			m.meter.ConsecutiveFailures = 0
		} else {
			m.meter.ConsecutiveFailures++
			if errors.Is(err, core.ErrNotSupported) {
				m.meter.Mode = "unavailable"
			}
		}
		m.meterMu.Unlock()
		if err != nil {
			if !errors.Is(err, core.ErrNotSupported) {
				a.warnCollect(string(m.spec.Type), err)
			}
			continue
		}
		all = append(all, ds)
	}
	merged := model.MergeDeltas(all...)
	kept := merged[:0]
	for _, d := range merged {
		if !model.IsLimiterCounter(d.UserID) && !model.IsDiagnosticCounter(d.UserID) {
			kept = append(kept, d)
		}
	}
	merged = kept
	// Game session deltas ride the same batch: a batch is queued when
	// either side has something to say, so session metering keeps
	// flowing on nodes whose game inbounds carry no counted traffic
	// deltas this round.
	sessionDeltas := a.game.deltas(time.Now())
	// OpenVPN connection / auth events ride the same batch for the
	// same reason: the durable queue is what guarantees the panel's
	// audit history survives a dropped stream, and an event-only
	// round (a failed login meters no traffic) must still queue one.
	var ovpnEvents []*polarisv1.OVPNEvent
	for _, m := range ms {
		src, ok := m.adapter.(core.OVPNEventSource)
		if !ok {
			continue
		}
		for _, ev := range src.DrainOVPNEvents() {
			lockedUntil := int64(0)
			if !ev.LockedUntil.IsZero() {
				lockedUntil = ev.LockedUntil.Unix()
			}
			ovpnEvents = append(ovpnEvents, &polarisv1.OVPNEvent{
				InboundId: ev.InboundID, Kind: ev.Kind, UserId: ev.UserID, Cn: ev.CN,
				RemoteIp: ev.RemoteIP, VirtualIp: ev.VirtualIP,
				BytesIn: ev.BytesIn, BytesOut: ev.BytesOut, At: ev.At.Unix(),
				LockedUntil: lockedUntil,
			})
		}
	}
	if len(merged) == 0 && len(sessionDeltas) == 0 && len(ovpnEvents) == 0 {
		return
	}
	b := &polarisv1.TrafficBatch{BatchId: store.NewID(), CollectedAt: time.Now().Unix()}
	for _, d := range merged {
		b.Users = append(b.Users, &polarisv1.UserTraffic{UserId: d.UserID, InboundId: d.InboundID, Up: d.Up, Down: d.Down})
	}
	b.GameSessions = sessionDeltas
	b.OvpnEvents = ovpnEvents
	a.queueMu.Lock()
	if a.epoch == "" { // loadQueue not run (tests); start an epoch now
		a.epoch, a.nextSeq = store.NewID(), 1
	}
	b.Epoch, b.Seq = a.epoch, a.nextSeq
	a.nextSeq++
	a.queue = append(a.queue, b)
	if len(a.queue) > 50000 { // ~5 days at 10s; drop oldest beyond that
		a.queueDropped += uint64(len(a.queue) - 50000)
		if a.log != nil {
			a.log.Error("traffic queue capacity exceeded; dropping oldest unconfirmed batches", "dropped", len(a.queue)-50000)
		}
		a.queue = a.queue[len(a.queue)-50000:]
	}
	_ = a.saveQueue()
	a.queueMu.Unlock()
}

// warnCollect logs a traffic collection failure at most every 10 minutes
// per core: lost counters are silent otherwise, and user traffic goes missing.
func (a *Agent) warnCollect(coreType string, err error) {
	a.collectWarnMu.Lock()
	defer a.collectWarnMu.Unlock()
	if a.collectWarned == nil {
		a.collectWarned = map[string]time.Time{}
	}
	if time.Since(a.collectWarned[coreType]) < 10*time.Minute {
		a.log.Debug("collect traffic", "core", coreType, "err", err)
		return
	}
	a.collectWarned[coreType] = time.Now()
	a.log.Warn("collect traffic failed; user traffic from this core is not counted", "core", coreType, "err", err)
}

// flushTraffic uploads queued batches until the queue is empty or the
// panel stops accepting. The queue lock is not held during the call, so
// collection and core reloads never wait on a slow panel.
func (a *Agent) flushTraffic(ctx context.Context) {
	a.flushMu.Lock()
	defer a.flushMu.Unlock()
	for {
		a.queueMu.Lock()
		if a.queueDirty && a.saveQueue() != nil {
			a.queueMu.Unlock()
			return
		}
		n := len(a.queue)
		if n > 200 {
			n = 200
		}
		chunk := append([]*polarisv1.TrafficBatch(nil), a.queue[:n]...)
		a.queueMu.Unlock()
		if n == 0 {
			return
		}
		resp, err := a.client.ReportTraffic(ctx, connect.NewRequest(&polarisv1.ReportTrafficRequest{Batches: chunk}))
		if err != nil {
			return
		}
		ok := map[string]bool{}
		for _, id := range resp.Msg.AcceptedBatchIds {
			ok[id] = true
		}
		a.queueMu.Lock()
		rest := a.queue[:0:0]
		for _, b := range a.queue {
			if !ok[b.BatchId] {
				rest = append(rest, b)
			}
		}
		removed := len(rest) != len(a.queue)
		if removed {
			a.queue = rest
			if a.saveQueue() != nil {
				a.queueMu.Unlock()
				return
			}
		}
		a.queueMu.Unlock()
		if !removed {
			return
		}
	}
}

func (a *Agent) trafficQueueStatus() *polarisv1.TrafficQueueStatus {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	st := &polarisv1.TrafficQueueStatus{PendingBatches: uint32(len(a.queue)), PersistenceFailed: a.queueDirty, DroppedBatches: a.queueDropped}
	if len(a.queue) > 0 {
		st.OldestUnackedAt = a.queue[0].CollectedAt
	}
	return st
}
