package panel

import (
	"context"
	"hash/fnv"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Scheduled streaming-unlock checks (design docs/design/media-unlock-
// check.md D3): a Leader job re-checks every supported, online node
// once its last verdict is older than the configured interval. A
// per-node hash shift (up to 30 minutes) keeps a fleet that was first
// checked in the same tick from re-checking in lockstep forever.

func (s *Server) mediaCheckEnabled() bool {
	return s.st.GetSetting("media_check_enabled", "true") == "true"
}

func (s *Server) mediaCheckInterval() time.Duration {
	hours, err := strconv.Atoi(s.st.GetSetting("media_check_interval_hours", "24"))
	if err != nil {
		hours = 24
	}
	hours = min(max(hours, 6), 168)
	return time.Duration(hours) * time.Hour
}

// mediaIntervalFor applies the node's stable jitter shift.
func mediaIntervalFor(nodeID string, interval time.Duration) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(nodeID))
	shift := time.Duration(h.Sum32()%1800) * time.Second
	if interval <= shift {
		return interval
	}
	return interval - shift
}

func mediaCheckDue(last, now time.Time, interval time.Duration) bool {
	if last.IsZero() {
		return true
	}
	return !now.Before(last.Add(interval))
}

func (s *Server) runScheduledMediaChecks() {
	s.pollUnlockHealth()
	if !s.isLeader() {
		return
	}
	s.reconcileUnlockFailover()
	if !s.mediaCheckBusy.CompareAndSwap(false, true) {
		return
	}
	defer s.mediaCheckBusy.Store(false)
	ctx, cancel := context.WithTimeout(s.ctxBG(), 8*time.Minute)
	defer cancel()
	s.runDueMediaChecks(ctx, time.Now().UTC())
}

func (s *Server) runDueMediaChecks(ctx context.Context, now time.Time) {
	if !s.mediaCheckEnabled() || ctx.Err() != nil {
		return
	}
	interval := s.mediaCheckInterval()
	var nodes []store.Node
	if err := s.st.DB.Find(&nodes).Error; err != nil {
		slog.Warn("media check: list nodes", "error", err)
		return
	}
	last := make(map[string]time.Time)
	var rows []store.NodeMediaCheck
	if err := s.st.DB.Find(&rows).Error; err != nil {
		slog.Warn("media check: list results", "error", err)
		return
	}
	for _, r := range rows {
		if r.CheckedAt.After(last[r.NodeID]) {
			last[r.NodeID] = r.CheckedAt
		}
	}
	due := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if !contains(n.AgentFeatures.V, model.MediaCheckFeature) || !s.hub.Online(n.ID) {
			continue
		}
		if mediaCheckDue(last[n.ID], now, mediaIntervalFor(n.ID, interval)) {
			due = append(due, n.ID)
		}
	}
	// Stable order so a capped tick resumes where the last one stopped
	// (checked nodes drop out of the due set once they have fresh rows).
	sort.Strings(due)
	if len(due) > 8 {
		due = due[:8]
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(id string) {
			defer func() { <-sem; wg.Done() }()
			if err := s.runMediaCheck(ctx, id); err != nil {
				slog.Debug("scheduled media check failed", "node", id, "error", err)
			}
		}(id)
	}
	wg.Wait()
}
