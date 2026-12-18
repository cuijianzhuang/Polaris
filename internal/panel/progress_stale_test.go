package panel

import (
	"testing"
	"time"
)

// An active progress whose agent stopped reporting (its terminal emit
// was lost across a self-upgrade restart) must not stay on the node
// card forever; a live one and a just-finished one must stay.
func TestNodeProgressStaleActiveExpires(t *testing.T) {
	s := &Server{progress: map[string]*nodeProgress{}}
	now := time.Now()
	s.progress["fresh"] = &nodeProgress{Active: true, Stage: "下载 agent v1", At: now}
	s.progress["stale"] = &nodeProgress{Active: true, Stage: "下载 agent v1", Done: 14, Total: 25, At: now.Add(-progressStale - time.Minute)}
	s.progress["done"] = &nodeProgress{Active: false, Stage: "下载 agent v1", At: now}

	if p := s.nodeProgressFor("fresh"); p == nil {
		t.Fatal("fresh active progress dropped")
	}
	if p := s.nodeProgressFor("stale"); p != nil {
		t.Fatalf("stale active progress kept: %+v", p)
	}
	if _, ok := s.progress["stale"]; ok {
		t.Fatal("stale entry not deleted")
	}
	if p := s.nodeProgressFor("done"); p == nil {
		t.Fatal("finished progress within linger dropped")
	}
}
