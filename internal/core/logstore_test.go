package core

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// plantLogFile writes a store day file of exactly size bytes.
func plantLogFile(t *testing.T, dir, source string, day time.Time, size int) string {
	t.Helper()
	name := logFileName(source, day.Format("2006-01-02"))
	path := filepath.Join(dir, name)
	line := "2026-01-01T00:00:00.000+08:00 planted\n"
	var b strings.Builder
	for b.Len() < size {
		b.WriteString(line)
	}
	if err := os.WriteFile(path, []byte(b.String()[:size]), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// The age gate: files inside the 7-day window survive cleanup,
// older ones go, and files the store does not own are left alone.
func TestLogStoreCleanupByAge(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := plantLogFile(t, dir, "charon", now.AddDate(0, 0, -8), 100)
	edge := plantLogFile(t, dir, "charon", now.AddDate(0, 0, -6), 100)
	today := plantLogFile(t, dir, "charon", now, 100)
	otherOld := plantLogFile(t, dir, "xl2tpd", now.AddDate(0, 0, -30), 100)
	foreign := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(foreign, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := NewLogStore(dir) // construction runs the first cleanup pass
	defer s.Close()
	if exists(old) || exists(otherOld) {
		t.Fatal("expired day files were not deleted")
	}
	if !exists(edge) || !exists(today) {
		t.Fatal("files inside the 7-day window were deleted")
	}
	if !exists(foreign) {
		t.Fatal("cleanup deleted a file the store does not own")
	}
}

// The size gate: over the cap, the oldest files go first until the
// store fits again, regardless of the age window.
func TestLogStoreCleanupBySize(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	d2 := plantLogFile(t, dir, "charon", now.AddDate(0, 0, -2), 200)
	d1 := plantLogFile(t, dir, "charon", now.AddDate(0, 0, -1), 200)
	d0 := plantLogFile(t, dir, "charon", now, 200)

	s := NewLogStore(dir)
	defer s.Close()
	s.maxBytes = 300 // test-only shrink of the 50 MB production cap
	s.Cleanup()
	if exists(d2) || exists(d1) {
		t.Fatal("oldest files were not deleted down to the cap")
	}
	if !exists(d0) {
		t.Fatal("newest file was deleted while older ones remained over cap")
	}
}

// The file a source is actively appending to is never deleted,
// even when it is expired and the store is over the cap; once the
// handle is released it becomes eligible like any other file.
func TestLogStoreCleanupSkipsActiveFile(t *testing.T) {
	dir := t.TempDir()
	s := NewLogStore(dir)
	past := time.Now().AddDate(0, 0, -8)
	s.now = func() time.Time { return past }
	s.Append("charon", "line from eight days ago")
	active := filepath.Join(dir, logFileName("charon", past.Format("2006-01-02")))
	if !exists(active) {
		t.Fatal("append did not create the day file")
	}

	s.now = time.Now
	s.maxBytes = 1 // force the size gate to want everything gone
	s.Cleanup()
	if !exists(active) {
		t.Fatal("cleanup deleted the file being appended to")
	}
	got := s.Last("charon", 10)
	if len(got) != 1 || !strings.Contains(got[0], "line from eight days ago") {
		t.Fatalf("active file content lost: %v", got)
	}

	s.Close() // releases the handle; the file is now fair game
	s.Cleanup()
	if exists(active) {
		t.Fatal("released expired file was not cleaned up")
	}
}

// History survives a restart: a fresh store over the same
// directory reads back what a previous one appended, timestamps
// and all, and Last honours its window from the newest end.
func TestLogStoreLastAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	s1 := NewLogStore(dir)
	for _, line := range []string{"first", "second", "third"} {
		s1.Append("charon", line)
	}
	s1.Close()

	s2 := NewLogStore(dir)
	defer s2.Close()
	got := s2.Last("charon", 10)
	if len(got) != 3 {
		t.Fatalf("read back %d lines, want 3: %v", len(got), got)
	}
	for i, want := range []string{"first", "second", "third"} {
		if !strings.Contains(got[i], want) {
			t.Fatalf("line %d = %q, want it to contain %q", i, got[i], want)
		}
		if !strings.HasPrefix(got[i], time.Now().Format("2006-01-02")+"T") {
			t.Fatalf("line %d lacks the pump-side timestamp: %q", i, got[i])
		}
	}
	if tail := s2.Last("charon", 2); len(tail) != 2 || !strings.Contains(tail[0], "second") {
		t.Fatalf("Last(2) = %v, want the newest two lines", tail)
	}
	if other := s2.Last("xl2tpd", 10); len(other) != 0 {
		t.Fatalf("source isolation broken, xl2tpd read: %v", other)
	}
}

// End to end at the Process seam: a supervised process teeing into
// a store serves Logs() from disk — past the 500-line ring window —
// and a brand-new Process (an agent restart: empty ring) over the
// same store still serves the full history.
func TestProcessPersistServesHistoryPastRing(t *testing.T) {
	dir := t.TempDir()
	store := NewLogStore(filepath.Join(dir, "logs"))
	defer store.Close()
	script := "i=1; while [ $i -le 600 ]; do echo line-$i; i=$((i+1)); done; echo marker-done; sleep 30"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	p := NewProcess("persist", "/bin/sh", dir, log, "-c", script)
	p.Persist = store
	p.PersistSource = "charon"
	if err := p.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Stop(context.Background()) }()

	deadline := time.Now().Add(10 * time.Second)
	var got []string
	for time.Now().Before(deadline) {
		got = p.Logs(2000)
		if len(got) > 0 && strings.Contains(got[len(got)-1], "marker-done") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(got) != 601 {
		t.Fatalf("Logs served %d lines, want all 601 from disk (ring alone caps at 500)", len(got))
	}
	if !strings.Contains(got[0], "line-1") || !strings.Contains(got[600], "marker-done") {
		t.Fatalf("history endpoints wrong: first=%q last=%q", got[0], got[600])
	}
	if !strings.Contains(got[0], "T") || !strings.HasSuffix(got[0], " line-1") {
		t.Fatalf("stored line lacks pump timestamp prefix: %q", got[0])
	}

	// A fresh process has an empty ring; the store still answers.
	p2 := NewProcess("persist", "/bin/sh", dir, log, "-c", "sleep 30")
	p2.Persist = store
	p2.PersistSource = "charon"
	if hist := p2.Logs(2000); len(hist) != 601 {
		t.Fatalf("after restart Logs served %d lines, want 601", len(hist))
	}
}
