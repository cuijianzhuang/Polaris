package panel

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

func TestMediaCheckDue(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if !mediaCheckDue(time.Time{}, now, 24*time.Hour) {
		t.Fatal("never checked must be due")
	}
	if mediaCheckDue(now.Add(-time.Hour), now, 24*time.Hour) {
		t.Fatal("fresh check must not be due")
	}
	if !mediaCheckDue(now.Add(-25*time.Hour), now, 24*time.Hour) {
		t.Fatal("stale check must be due")
	}
	// Jitter only ever shortens the interval, by less than 30 minutes.
	iv := mediaIntervalFor("some-node", 24*time.Hour)
	if iv > 24*time.Hour || iv < 24*time.Hour-30*time.Minute {
		t.Fatal("jitter out of range", iv)
	}
	if mediaIntervalFor("some-node", 24*time.Hour) != iv {
		t.Fatal("jitter must be stable per node")
	}
}

// countingMediaAgent is fakeMediaAgent with a command counter.
func countingMediaAgent(t *testing.T, s *Server, count *atomic.Int32) func() {
	t.Helper()
	conn := s.hub.register("media")
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case m := <-conn.out:
				cmd := m.GetCommand()
				if cmd == nil || cmd.Kind != model.MediaCheckFeature {
					continue
				}
				count.Add(1)
				results := []model.MediaCheckResult{
					{Family: "v4", CheckedAt: time.Now().UTC(), Services: map[string]model.MediaServiceResult{"netflix": {Status: model.MediaStatusFull, Region: "US"}}},
					{Family: "v6", CheckedAt: time.Now().UTC(), Services: map[string]model.MediaServiceResult{"netflix": {Status: model.MediaStatusFull, Region: "US"}}},
				}
				b, _ := json.Marshal(results)
				s.hub.resolve("media", &polarisv1.CommandResult{Id: cmd.Id, Ok: true, Output: string(b)})
			}
		}
	}()
	return func() { close(stop); s.hub.unregister(conn) }
}

func TestRunDueMediaChecks(t *testing.T) {
	s, _ := mediaCheckFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	var count atomic.Int32

	// Offline: never-checked node still does not run.
	s.runDueMediaChecks(ctx, now)
	if count.Load() != 0 {
		t.Fatal("offline node must not be checked")
	}

	stop := countingMediaAgent(t, s, &count)
	defer stop()

	// Online + never checked → runs once, stores both families.
	s.runDueMediaChecks(ctx, now)
	if count.Load() != 1 {
		t.Fatal("first run count", count.Load())
	}
	var rows []store.NodeMediaCheck
	s.st.DB.Find(&rows)
	if len(rows) != 2 {
		t.Fatal("first run should store 2 rows", len(rows))
	}
	// Fresh rows → not due an hour later.
	s.runDueMediaChecks(ctx, now.Add(time.Hour))
	if count.Load() != 1 {
		t.Fatal("fresh rows must not re-run", count.Load())
	}
	// Disabled globally → even a stale node does not run.
	if err := s.st.SetSetting("media_check_enabled", "false"); err != nil {
		t.Fatal(err)
	}
	s.runDueMediaChecks(ctx, now.Add(72*time.Hour))
	if count.Load() != 1 {
		t.Fatal("disabled scheduler must not run", count.Load())
	}
	// Re-enabled + stale → runs again.
	if err := s.st.SetSetting("media_check_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	s.runDueMediaChecks(ctx, now.Add(72*time.Hour))
	if count.Load() != 2 {
		t.Fatal("stale node should re-run", count.Load())
	}
}
