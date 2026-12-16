package core

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// LogStore persists supervised process output to per-day files on
// disk, complementing the in-memory Ring a Process always keeps:
// the ring is the fast recent window (500 lines, lost on restart),
// the store is the durable history behind it. A Process opts in by
// pointing its Persist field at a store (see Process); the store
// itself is core-agnostic — the agent hands one to the cores whose
// daemon output operators need to survive restarts (today the two
// VPN cores, strongSwan and OpenVPN).
//
// Layout: one file per source per day, "<source>-2006-01-02.log",
// in the store directory. Every stored line is prefixed with the
// pump-side timestamp (RFC 3339, milliseconds), so history stays
// timed even for daemons whose own output carries no clock.
//
// Retention is a double gate, enforced by Cleanup: files older than
// LogKeepDays are deleted, and while the store's total size exceeds
// LogMaxBytes the oldest files go too. The file a source is
// currently appending to is never deleted. Cleanup runs when the
// store is opened, when a source rolls over to a new day, and after
// every LogCleanupEvery bytes of new output — no background
// scheduler.
const (
	// LogKeepDays is how many calendar days of log files a store
	// retains, today included.
	LogKeepDays = 7
	// LogMaxBytes caps the total size of one store (one core on one
	// node), across all its sources and days.
	LogMaxBytes = 50 << 20
	// logCleanupEvery is the write volume between opportunistic
	// cleanup passes on the append path.
	logCleanupEvery = 4 << 20
)

type LogStore struct {
	dir      string
	keepDays int
	maxBytes int64
	now      func() time.Time

	mu      sync.Mutex
	open    map[string]*logSink
	written int64 // bytes appended since the last cleanup pass
	broken  bool  // directory unusable: Append/Last quietly no-op
}

type logSink struct {
	day  string // 2006-01-02 of the open file
	path string
	f    *os.File
}

// NewLogStore opens (creating if needed) the store rooted at dir
// and runs a first cleanup pass. A store whose directory cannot be
// created is returned broken rather than nil: persistence must
// never take a core down, it just silently stays memory-only.
func NewLogStore(dir string) *LogStore {
	s := &LogStore{
		dir:      dir,
		keepDays: LogKeepDays,
		maxBytes: LogMaxBytes,
		now:      time.Now,
		open:     map[string]*logSink{},
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.broken = true
		return s
	}
	s.Cleanup()
	return s
}

// logFileName is the on-disk name for one source on one day.
func logFileName(source, day string) string {
	return sanitizeLogSource(source) + "-" + day + ".log"
}

// sanitizeLogSource keeps a source name safe as a filename stem:
// tags and process names are slugs already, anything unexpected is
// folded to '-'.
func sanitizeLogSource(source string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, source)
}

// parseLogFileDay extracts the day from a store filename, reading
// from the end so sources may themselves contain dashes and digits.
func parseLogFileDay(name string) (string, bool) {
	if !strings.HasSuffix(name, ".log") {
		return "", false
	}
	stem := strings.TrimSuffix(name, ".log")
	if len(stem) < 11 { // "-2006-01-02"
		return "", false
	}
	day := stem[len(stem)-10:]
	if stem[len(stem)-11] != '-' {
		return "", false
	}
	if _, err := time.Parse("2006-01-02", day); err != nil {
		return "", false
	}
	return day, true
}

// Append stores one output line for source, prefixed with the
// current pump-side time. Errors are swallowed on purpose: a full
// or vanished disk must not stall the process output pump.
func (s *LogStore) Append(source, line string) {
	if s == nil || s.broken {
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	sk, err := s.sinkLocked(source, now)
	if err != nil {
		return
	}
	n, err := fmt.Fprintf(sk.f, "%s %s\n", now.Format("2006-01-02T15:04:05.000Z07:00"), line)
	if err != nil {
		return
	}
	s.written += int64(n)
	if s.written >= logCleanupEvery {
		s.written = 0
		s.cleanupLocked()
	}
}

// sinkLocked returns the open file for source's current day,
// rolling over (and cleaning up) when the day has moved on.
func (s *LogStore) sinkLocked(source string, now time.Time) (*logSink, error) {
	day := now.Format("2006-01-02")
	if sk, ok := s.open[source]; ok {
		if sk.day == day {
			return sk, nil
		}
		_ = sk.f.Close()
		delete(s.open, source)
		s.cleanupLocked() // a new day may have expired the oldest files
	}
	path := filepath.Join(s.dir, logFileName(source, day))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	sk := &logSink{day: day, path: path, f: f}
	s.open[source] = sk
	return sk, nil
}

// Last returns up to n stored lines for source in chronological
// order (n <= 0: everything retained). It reads day files newest
// first, tail-first within each file, so a small n never scans the
// whole archive.
func (s *LogStore) Last(source string, n int) []string {
	if s == nil || s.broken {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	files := s.dayFilesLocked(source)
	var out []string
	for i := len(files) - 1; i >= 0; i-- {
		want := 0 // whole file
		if n > 0 {
			want = n - len(out)
			if want <= 0 {
				break
			}
		}
		lines := tailLogLines(files[i], want)
		out = append(lines, out...)
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// dayFilesLocked lists source's day files, oldest first.
func (s *LogStore) dayFilesLocked(source string) []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	prefix := sanitizeLogSource(source) + "-"
	var files []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		// The remainder must be exactly one day file ("2006-01-02.log"),
		// so a source whose name prefixes another ("jp" vs "jp2")
		// never reads the other source's files.
		if len(e.Name())-len(prefix) != len("2006-01-02.log") {
			continue
		}
		if _, ok := parseLogFileDay(e.Name()); ok {
			files = append(files, filepath.Join(s.dir, e.Name()))
		}
	}
	sort.Strings(files) // ISO days sort chronologically
	return files
}

// tailLogLines reads the last want lines of a file (want <= 0: the
// whole file), growing the read window from the end until enough
// lines are covered.
func tailLogLines(path string, want int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return nil
	}
	size := st.Size()
	window := int64(64 << 10)
	if want <= 0 || window > size {
		window = size
	}
	for {
		buf := make([]byte, window)
		if _, err := f.ReadAt(buf, size-window); err != nil {
			return nil
		}
		text := string(buf)
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		if window < size {
			// The first line is almost surely partial; drop it.
			lines = lines[1:]
		}
		if want > 0 && len(lines) < want && window < size {
			window *= 4
			if window > size {
				window = size
			}
			continue
		}
		if want > 0 && len(lines) > want {
			lines = lines[len(lines)-want:]
		}
		return lines
	}
}

// Cleanup enforces the retention gates now. Safe to call any time.
func (s *LogStore) Cleanup() {
	if s == nil || s.broken {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked()
}

func (s *LogStore) cleanupLocked() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	active := map[string]bool{}
	for _, sk := range s.open {
		active[sk.path] = true
	}
	cutoff := s.now().AddDate(0, 0, -(s.keepDays - 1)).Format("2006-01-02")
	type kept struct {
		path string
		day  string
		size int64
	}
	var files []kept
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		day, ok := parseLogFileDay(e.Name())
		if !ok {
			continue
		}
		path := filepath.Join(s.dir, e.Name())
		if day < cutoff && !active[path] {
			_ = os.Remove(path)
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, kept{path, day, info.Size()})
		total += info.Size()
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].day != files[j].day {
			return files[i].day < files[j].day
		}
		return files[i].path < files[j].path
	})
	for _, k := range files {
		if total <= s.maxBytes {
			break
		}
		if active[k.path] {
			continue // never pull the file a writer is appending to
		}
		if err := os.Remove(k.path); err == nil {
			total -= k.size
		}
	}
}

// Close releases the open file handles. It is not terminal: the
// next Append reopens lazily, so adapters may call it whenever a
// core stops.
func (s *LogStore) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for src, sk := range s.open {
		_ = sk.f.Close()
		delete(s.open, src)
	}
}
