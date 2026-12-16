package openvpn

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

// Through procFor (the production construction path), a LogStore
// handed in via Options makes the instance's daemon output
// persistent: Logs() serves the full stream from disk, past the
// ring's 500 lines. Instances built by hand without a store keep
// the ring-only behaviour covered in logs_test.go.
func TestAdapterLogsPersistedPastRing(t *testing.T) {
	var body strings.Builder
	for i := 1; i <= 600; i++ {
		fmt.Fprintf(&body, "echo ovpn-line-%d\n", i)
	}
	body.WriteString("echo ovpn-marker\n")
	work := t.TempDir()
	store := core.NewLogStore(filepath.Join(work, "logs"))
	defer store.Close()
	a := New(core.Options{Version: "2.6", WorkDir: work, BinPath: fakeDaemon(t, body.String()), LogStore: store,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	inst := &instance{tag: "ovpn-jp", inboundID: "i-jp", users: map[string]string{},
		cfgPath: filepath.Join(work, "server.conf")}
	a.insts[inst.tag] = inst
	proc := a.procFor(inst)
	if proc.Persist == nil {
		t.Fatal("procFor did not wire the LogStore into the instance process")
	}
	if err := proc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Stop(context.Background()) })

	got := waitForLogs(t, func() []string { return a.Logs(2000) }, func(ls []string) bool {
		return len(ls) > 0 && strings.Contains(ls[len(ls)-1], "ovpn-marker")
	})
	if len(got) != 601 {
		t.Fatalf("persisted Logs served %d lines, want all 601", len(got))
	}
	if !strings.HasSuffix(got[0], " ovpn-line-1") {
		t.Fatalf("oldest persisted line = %q, want the timestamped ovpn-line-1", got[0])
	}
}
