package agent

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// rollbackSpec is the panel's desired spec while it still points at
// the bad new version; rollbackCore rewrites the core's version to
// the rollback target before applying.
func rollbackSpec(rev int64, ver string, ins ...model.Inbound) *model.NodeSpec {
	return &model.NodeSpec{NodeID: "n1", Rev: rev,
		Cores: []model.CoreSpec{{Type: model.CoreXray, Version: ver}}, Inbounds: ins}
}

// Already on the target version and running: success without even
// fetching the spec (the panel may re-issue the command freely).
func TestRollbackCoreIdempotent(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false)
	setRunning(xr, true)
	a := newFakeAgent(t, xr)
	a.cores[model.CoreXray].spec.Version = "1.0.0"
	a.specFetcher = func(context.Context, int64) (*model.NodeSpec, error) {
		return nil, errors.New("spec fetch must not happen when already rolled back")
	}
	out, err := a.rollbackCore(context.Background(), model.CoreXray, "1.0.0")
	if err != nil {
		t.Fatalf("idempotent rollback: %v", err)
	}
	if out == "" {
		t.Fatal("expected a status message")
	}
}

// The incident end state: the version pointer is back on the old
// version but the core was never started again. rollbackCore must
// converge from the fetched spec (whose core version it rewrites to
// the target) and leave the core running.
func TestRollbackCoreStartsCoreOnTargetVersion(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false) // on 1.0.0, not running
	a := newFakeAgent(t, xr)
	a.cores[model.CoreXray].spec.Version = "1.0.0"
	p := freePortT(t)
	a.specFetcher = func(context.Context, int64) (*model.NodeSpec, error) {
		// The panel's desired spec still says the bad 2.0.0 here;
		// the command's target wins.
		return rollbackSpec(9, "2.0.0", vlessIn(model.CoreXray, "xa", p, ru1)), nil
	}
	if _, err := a.rollbackCore(context.Background(), model.CoreXray, "1.0.0"); err != nil {
		t.Fatalf("rollback converge: %v", err)
	}
	if st := xr.Health(context.Background()); !st.Running {
		t.Fatal("core not running after rollback")
	}
	if got := a.cores[model.CoreXray].spec.Version; got != "1.0.0" {
		t.Fatalf("core version = %s, want 1.0.0", got)
	}
}

// The sequence survives the panel going away: even with the
// caller's context already canceled (stream dropped the moment the
// command landed), the rollback runs to completion.
func TestRollbackCoreSurvivesCallerDisconnect(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false)
	a := newFakeAgent(t, xr)
	a.cores[model.CoreXray].spec.Version = "1.0.0"
	p := freePortT(t)
	a.specFetcher = func(ctx context.Context, _ int64) (*model.NodeSpec, error) {
		if err := ctx.Err(); err != nil {
			return nil, err // a fetcher honoring a dead stream context
		}
		return rollbackSpec(9, "2.0.0", vlessIn(model.CoreXray, "xa", p, ru1)), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // panel disconnected before the sequence even started
	if _, err := a.rollbackCore(ctx, model.CoreXray, "1.0.0"); err != nil {
		t.Fatalf("rollback with a dead caller context: %v", err)
	}
	if st := xr.Health(context.Background()); !st.Running {
		t.Fatal("core not running after rollback")
	}
}

// When the target version cannot be installed, the rollback reports
// the failure and the currently running (new) core is left alone.
func TestRollbackCoreInstallFailureKeepsCurrentCore(t *testing.T) {
	t.Parallel()
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false)
	setRunning(xr, true)
	a := newFakeAgent(t, xr)
	a.cores[model.CoreXray].spec.Version = "2.0.0"
	a.installer = &Installer{Dir: filepath.Join(a.cfg.DataDir, "cores"),
		HTTP: &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline test transport")
		})}}
	p := freePortT(t)
	a.specFetcher = func(context.Context, int64) (*model.NodeSpec, error) {
		return rollbackSpec(9, "2.0.0", vlessIn(model.CoreXray, "xa", p, ru1)), nil
	}
	if _, err := a.rollbackCore(context.Background(), model.CoreXray, "1.0.0"); err == nil {
		t.Fatal("rollback to an uninstallable version succeeded")
	}
	if st := xr.Health(context.Background()); !st.Running {
		t.Fatal("running core was disturbed by the failed rollback")
	}
	if got := a.cores[model.CoreXray].spec.Version; got != "2.0.0" {
		t.Fatalf("core version = %s, want 2.0.0 (unchanged)", got)
	}
}
