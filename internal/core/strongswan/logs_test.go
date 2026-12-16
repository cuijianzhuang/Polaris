package strongswan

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

// fakeDaemon writes an executable shell script that behaves like a
// daemon for log purposes: it prints the given shell snippet's output
// and then stays alive (Process.Start treats an early exit as a
// startup failure).
func fakeDaemon(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-daemon.sh")
	script := "#!/bin/sh\n" + body + "\nsleep 30\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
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

// The rendered strongswan.conf must pin charon's log destination to
// stderr: that stream is what the supervising Process captures into
// the ring buffer Adapter.Logs reads. Without the filelog section
// charon logs wherever its build defaults put it and the panel's log
// pane stays empty.
func TestRenderCharonConfLogsToStderr(t *testing.T) {
	o := testOpts(t)
	a := New(o)
	if _, err := a.Render(ikeSpec()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(o.WorkDir, "strongswan.conf"))
	if err != nil {
		t.Fatal(err)
	}
	conf := string(raw)
	for _, want := range []string{"filelog", "stderr", "default = 1", "time_format", "flush_line"} {
		if !strings.Contains(conf, want) {
			t.Fatalf("strongswan.conf lacks %q:\n%s", want, conf)
		}
	}
}

// Logs must surface what the supervised charon actually prints, on
// both streams (the Process merges stdout and stderr).
func TestAdapterLogsRealProcessOutput(t *testing.T) {
	bin := fakeDaemon(t, "echo charon-stdout-line\necho charon-stderr-line >&2")
	a := New(core.Options{Version: "6.2", WorkDir: t.TempDir(), BinPath: bin,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if a.proc == nil {
		t.Fatal("adapter did not create the charon process")
	}
	if err := a.proc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.proc.Stop(context.Background()) })

	got := waitForLogs(t, func() []string { return a.Logs(50) }, func(ls []string) bool {
		s := strings.Join(ls, "\n")
		return strings.Contains(s, "charon-stdout-line") && strings.Contains(s, "charon-stderr-line")
	})
	if len(got) == 0 {
		t.Fatal("no logs captured")
	}
}

// The retention story is the Process ring buffer: fixed at 500
// lines, oldest overwritten once full, nothing ever written to a
// log file. Drive a real process past the cap and prove the bound
// holds and lines written after the wrap are still readable (the
// "rotation" can never strand a writer or a reader).
func TestAdapterLogsRingBounded(t *testing.T) {
	var body strings.Builder
	for i := 1; i <= 600; i++ {
		fmt.Fprintf(&body, "echo line-%d\n", i)
	}
	body.WriteString("echo after-wrap-marker\n")
	bin := fakeDaemon(t, body.String())
	a := New(core.Options{Version: "6.2", WorkDir: t.TempDir(), BinPath: bin,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := a.proc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.proc.Stop(context.Background()) })

	got := waitForLogs(t, func() []string { return a.Logs(2000) }, func(ls []string) bool {
		return len(ls) > 0 && strings.Contains(ls[len(ls)-1], "after-wrap-marker")
	})
	if len(got) != 500 {
		t.Fatalf("ring holds %d lines, want the 500-line cap", len(got))
	}
	// 601 lines total (600 numbered + marker): the oldest 101 were
	// overwritten, so the first surviving line is line-102.
	if got[0] != "line-102" {
		t.Fatalf("oldest surviving line = %q, want line-102", got[0])
	}
}
