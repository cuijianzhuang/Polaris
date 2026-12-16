package openvpn

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// fakeDaemon writes an executable shell script that prints the
// given snippet's output and then stays alive (Process.Start treats
// an early exit as a startup failure), standing in for the openvpn
// daemon, which logs to stdout/stderr in the foreground.
func fakeDaemon(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-openvpn.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func startInstance(t *testing.T, a *Adapter, tag, bin string) {
	t.Helper()
	inst := &instance{tag: tag, inboundID: "i-" + tag, users: map[string]string{}}
	inst.proc = core.NewProcess("openvpn-"+tag, bin, t.TempDir(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.insts[tag] = inst
	if err := inst.proc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.proc.Stop(context.Background()) })
}

func waitForLogs(t *testing.T, get func() []string, want func([]string) bool) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := get(); want(got) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	got := get()
	t.Fatalf("logs never matched; last seen %d lines: %v", len(got), got)
	return nil
}

// A single instance's logs pass through untagged, and the per-process
// ring buffer bounds them: 601 emitted lines leave exactly the last
// 500, with post-wrap lines still readable.
func TestAdapterLogsSingleInstance(t *testing.T) {
	var body strings.Builder
	for i := 1; i <= 600; i++ {
		fmt.Fprintf(&body, "echo ovpn-line-%d\n", i)
	}
	body.WriteString("echo ovpn-after-wrap\n")
	a := New(core.Options{Version: "2.6", WorkDir: t.TempDir()})
	startInstance(t, a, "ovpn-jp", fakeDaemon(t, body.String()))

	got := waitForLogs(t, func() []string { return a.Logs(2000) }, func(ls []string) bool {
		return len(ls) > 0 && strings.Contains(ls[len(ls)-1], "ovpn-after-wrap")
	})
	if len(got) != 500 {
		t.Fatalf("ring holds %d lines, want the 500-line cap", len(got))
	}
	if got[0] != "ovpn-line-102" {
		t.Fatalf("oldest surviving line = %q, want ovpn-line-102", got[0])
	}
	for _, l := range got {
		if strings.HasPrefix(l, "[") {
			t.Fatalf("single-instance logs must not be tagged: %q", l)
		}
	}
}

// With several daemons on one node the pane shows one stream, so
// every line carries its instance tag; the requested line count
// trims the merged stream.
func TestAdapterLogsMultiInstancePrefixed(t *testing.T) {
	a := New(core.Options{Version: "2.6", WorkDir: t.TempDir()})
	startInstance(t, a, "ovpn-jp", fakeDaemon(t, "echo jp-ready"))
	startInstance(t, a, "ovpn-us", fakeDaemon(t, "echo us-ready >&2"))

	got := waitForLogs(t, func() []string { return a.Logs(50) }, func(ls []string) bool {
		s := strings.Join(ls, "\n")
		return strings.Contains(s, "[ovpn-jp] jp-ready") && strings.Contains(s, "[ovpn-us] us-ready")
	})
	if len(got) != 2 {
		t.Fatalf("merged logs = %v, want exactly the two daemon lines", got)
	}
	if trimmed := a.Logs(1); len(trimmed) != 1 || !strings.Contains(trimmed[0], "us-ready") {
		t.Fatalf("Logs(1) = %v, want only the newest merged line", trimmed)
	}
}
