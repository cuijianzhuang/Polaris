package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// restartSpec is a one-core desired spec for restartCore tests. The core
// version is empty so ensureCore keeps the fake adapter already in a.cores.
func restartSpec(rev int64, ins ...model.Inbound) *model.NodeSpec {
	return &model.NodeSpec{NodeID: "n1", Rev: rev,
		Cores: []model.CoreSpec{{Type: model.CoreXray}}, Inbounds: ins}
}

func setRunning(f *fakeCore, v bool) {
	f.mu.Lock()
	f.running = v
	f.mu.Unlock()
}

// A running core takes the in-place path: stop, then start, no spec fetch.
func TestRestartCoreRunningRestartsInPlace(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false)
	setRunning(xr, true)
	a := newFakeAgent(t, xr)
	a.specFetcher = func(context.Context, int64) (*model.NodeSpec, error) {
		return nil, errors.New("spec fetch must not happen for a running core")
	}
	if err := a.restartCore(context.Background(), model.CoreXray); err != nil {
		t.Fatalf("restart running core: %v", err)
	}
	calls := log.all()
	stop, start := slices.Index(calls, "xray:stop"), slices.Index(calls, "xray:start")
	if stop < 0 || start < 0 || start < stop {
		t.Fatalf("want stop before start, calls %v", calls)
	}
	if st := xr.Health(context.Background()); !st.Running {
		t.Fatal("core should be running after restart")
	}
}

// A stopped core (adapter exists, process dead — e.g. its start failed
// during apply) is converged from the desired spec and started.
func TestRestartCoreStoppedConvergesAndStarts(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false) // never started
	a := newFakeAgent(t, xr)
	p := freePortT(t)
	a.specFetcher = func(context.Context, int64) (*model.NodeSpec, error) {
		return restartSpec(7, vlessIn(model.CoreXray, "xa", p, ru1)), nil
	}
	if err := a.restartCore(context.Background(), model.CoreXray); err != nil {
		t.Fatalf("restart stopped core: %v", err)
	}
	if st := xr.Health(context.Background()); !st.Running {
		t.Fatal("core should be running after converge")
	}
	if !slices.Contains(log.all(), "xray:start") {
		t.Fatalf("want a start call, calls %v", log.all())
	}
}

// failStartCore renders and validates fine but its process never comes up.
type failStartCore struct{ *fakeCore }

func (f failStartCore) Start(context.Context) error {
	f.note("start")
	return errors.New("fake start failure")
}

func (f failStartCore) Reload(context.Context) error {
	f.note("reload")
	return errors.New("fake start failure")
}

// When the converge still cannot start the core, the adapter's real start
// error reaches the caller instead of a generic "not running".
func TestRestartCoreStartFailureSurfacesRealError(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	f := newFake(model.CoreXray, log, false)
	dir := t.TempDir()
	a := &Agent{cfg: Config{DataDir: dir}, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		cores: map[model.CoreType]*managed{}}
	a.cores[model.CoreXray] = &managed{spec: model.CoreSpec{Type: model.CoreXray},
		adapter: failStartCore{f}, cfgPath: filepath.Join(dir, "run", "xray.cfg")}
	p := freePortT(t)
	a.specFetcher = func(context.Context, int64) (*model.NodeSpec, error) {
		return restartSpec(7, vlessIn(model.CoreXray, "xa", p, ru1)), nil
	}
	err := a.restartCore(context.Background(), model.CoreXray)
	if err == nil || !strings.Contains(err.Error(), "fake start failure") {
		t.Fatalf("want the adapter's start error, got %v", err)
	}
	if strings.Contains(err.Error(), "is not running on this node") {
		t.Fatalf("generic dead-end error must not come back: %v", err)
	}
}

// Without a reachable panel the converge path reports the fetch failure.
func TestRestartCoreFetchFailure(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false)
	a := newFakeAgent(t, xr)
	a.specFetcher = func(context.Context, int64) (*model.NodeSpec, error) {
		return nil, errors.New("panel unreachable")
	}
	err := a.restartCore(context.Background(), model.CoreXray)
	if err == nil || !strings.Contains(err.Error(), "panel unreachable") {
		t.Fatalf("want the fetch error, got %v", err)
	}
}
