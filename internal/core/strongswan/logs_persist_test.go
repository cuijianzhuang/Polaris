package strongswan

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// With a LogStore wired in (the agent hands one to this core),
// Logs() serves charon's output from disk: the full stream past
// the ring's 500 lines, each line carrying the pump-side timestamp.
// The ring-only behaviour without a store is covered by
// TestAdapterLogsRingBounded.
func TestAdapterLogsPersistedPastRing(t *testing.T) {
	var body strings.Builder
	for i := 1; i <= 600; i++ {
		fmt.Fprintf(&body, "echo line-%d\n", i)
	}
	body.WriteString("echo after-wrap-marker\n")
	bin := fakeDaemon(t, body.String())
	work := t.TempDir()
	store := core.NewLogStore(filepath.Join(work, "logs"))
	defer store.Close()
	a := New(core.Options{Version: "6.2", WorkDir: work, BinPath: bin,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), LogStore: store})
	if err := a.proc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.proc.Stop(context.Background()) })

	got := waitForLogs(t, func() []string { return a.Logs(2000) }, func(ls []string) bool {
		return len(ls) > 0 && strings.Contains(ls[len(ls)-1], "after-wrap-marker")
	})
	if len(got) != 601 {
		t.Fatalf("persisted Logs served %d lines, want all 601", len(got))
	}
	if !strings.HasSuffix(got[0], " line-1") {
		t.Fatalf("oldest persisted line = %q, want the timestamped line-1", got[0])
	}
}
