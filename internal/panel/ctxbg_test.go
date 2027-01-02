package panel

import (
	"context"
	"testing"
	"time"
)

// ctxBG must never hand back nil: bare Servers (tests, CLI helpers) have
// no root context installed, and WithTimeout(nil) would panic in the
// background jobs that derive from it.
func TestCtxBGNilSafe(t *testing.T) {
	var nilServer *Server
	for name, s := range map[string]*Server{"nil server": nilServer, "bare server": {}} {
		ctx := s.ctxBG()
		if ctx == nil {
			t.Fatalf("%s: ctxBG() returned nil", name)
		}
		if ctx.Err() != nil {
			t.Fatalf("%s: ctxBG() already done: %v", name, ctx.Err())
		}
	}
}

// Once Run installs the signal context as the root, timeouts derived
// from ctxBG must end with it, so shutdown stops background jobs.
func TestCtxBGFollowsRootCancel(t *testing.T) {
	root, stop := context.WithCancel(context.Background())
	s := &Server{bg: root}
	ctx, cancel := context.WithTimeout(s.ctxBG(), time.Hour)
	defer cancel()
	stop()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("derived context did not end with the root context")
	}
}
