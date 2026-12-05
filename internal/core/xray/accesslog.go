package xray

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Destination-shape collection from the xray access log (design
// docs/design/p2p-shape-detection.md §4.2, batch 3). Xray has no
// connection-level API, so the only source of (user, destination) pairs
// is its access log — which is why this source is opt-in per node
// (NodeSpec.XrayAccessLog, default off): the log holds every user's
// destinations in plaintext on local disk and grows with connection
// count, not bytes. The agent tails it incrementally, feeds the shared
// DestAggregator and never ships a single raw line anywhere: only the
// aggregator's hourly counts leave the node.

const (
	accessLogName    = "xray-access.log"
	accessOffsetName = "xray-access.offset"
	// accessLogMaxBytes bounds the log's disk footprint: past it the
	// tailer truncates the file (xray holds it open in append mode, so
	// truncating under it is safe). 512MB of access lines is on the
	// order of ten million connections.
	accessLogMaxBytes = 512 << 20
	// accessReadMax bounds one poll's parse work; the rest is picked up
	// by the next poll two seconds later.
	accessReadMax      = 4 << 20
	accessPollInterval = 2 * time.Second
)

func (a *Adapter) accessLogPath() string    { return filepath.Join(a.opt.WorkDir, accessLogName) }
func (a *Adapter) accessOffsetPath() string { return filepath.Join(a.opt.WorkDir, accessOffsetName) }

// accessLogEnabled reports whether the most recently rendered spec
// opted this node into access-log collection.
func (a *Adapter) accessLogEnabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last != nil && a.last.XrayAccessLog
}

// startAccessTail launches the tailer goroutine if it is not running.
// The tailer itself follows the rendered spec: it tails while the node
// is opted in and cleans up (log + offset removed) while it is not, so
// toggling the switch — which reaches a running core through Reload,
// not Stop/Start — needs no lifecycle help from here.
func (a *Adapter) startAccessTail() {
	if a.opt.WorkDir == "" {
		return
	}
	a.mu.Lock()
	if a.tail != nil {
		a.mu.Unlock()
		return
	}
	t := &accessTailer{
		path: a.accessLogPath(), offsetPath: a.accessOffsetPath(),
		agg: a.destAgg, enabled: a.accessLogEnabled,
	}
	a.tail = t
	a.mu.Unlock()
	t.run()
}

func (a *Adapter) stopAccessTail() {
	a.mu.Lock()
	t := a.tail
	a.tail = nil
	a.mu.Unlock()
	if t != nil {
		t.stop()
	}
}

// CollectDestStats drains the finished destination-shape hour buckets
// for the agent to report. Implements core.DestStatsSource.
func (a *Adapter) CollectDestStats(now time.Time) []model.DestHourStat {
	return a.destAgg.Drain(now)
}

// DestStatsEnabled reports whether this node's xray is opted into
// access-log collection (and therefore producing shape data while it
// runs).
func (a *Adapter) DestStatsEnabled() bool { return a.accessLogEnabled() }

type accessTailer struct {
	path, offsetPath string
	agg              *core.DestAggregator
	enabled          func() bool

	mu      sync.Mutex
	offset  int64
	partial []byte
	cleaned bool // disabled-state cleanup already done

	cancel context.CancelFunc
	done   chan struct{}
}

func (t *accessTailer) run() {
	t.loadOffset()
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel, t.done = cancel, make(chan struct{})
	go func() {
		defer close(t.done)
		t.poll(time.Now().UTC())
		tk := time.NewTicker(accessPollInterval)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tk.C:
				t.poll(now.UTC())
			}
		}
	}()
}

func (t *accessTailer) stop() {
	t.cancel()
	<-t.done
}

func (t *accessTailer) loadOffset() {
	b, err := os.ReadFile(t.offsetPath)
	if err != nil {
		return
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && n >= 0 {
		t.offset = n
	}
}

func (t *accessTailer) saveOffset() {
	_ = os.WriteFile(t.offsetPath, []byte(strconv.FormatInt(t.offset, 10)), 0o600)
}

// poll consumes whatever the log gained since the last poll. While the
// node is opted out it removes the log and the persisted offset instead
// (a disabled node keeps no destination plaintext and no stale read
// position), then idles.
func (t *accessTailer) poll(now time.Time) {
	if !t.enabled() {
		t.mu.Lock()
		if !t.cleaned {
			t.cleaned = true
			t.offset, t.partial = 0, nil
			_ = os.Remove(t.path)
			_ = os.Remove(t.offsetPath)
		}
		t.mu.Unlock()
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleaned = false
	fi, err := os.Stat(t.path)
	if err != nil {
		return // xray has not created it yet
	}
	if fi.Size() > accessLogMaxBytes {
		if err := os.Truncate(t.path, 0); err == nil {
			t.offset, t.partial = 0, nil
			t.saveOffset()
			if fi, err = os.Stat(t.path); err != nil {
				return
			}
		}
	}
	if fi.Size() < t.offset {
		t.offset, t.partial = 0, nil // rotated or recreated smaller: start over
	}
	if fi.Size() == t.offset {
		return
	}
	f, err := os.Open(t.path)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, accessReadMax))
	if err != nil || len(data) == 0 {
		return
	}
	t.offset += int64(len(data))
	buf := append(t.partial, data...)
	for {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			break
		}
		if user, dst, udp, ok := parseAccessLine(string(buf[:i])); ok {
			t.agg.Observe(user, dst, udp, now)
		}
		buf = buf[i+1:]
	}
	t.partial = append(t.partial[:0], buf...)
	t.saveOffset()
}

// parseAccessLine extracts (user, destination, udp) from one xray
// access log line:
//
//	2026/12/05 17:00:00 [Info] [12345678] 198.51.100.1:40000 accepted tcp:203.0.113.7:443 [vless-in >> direct] email: u-123
//
// Xray writes the connecting user's id as the email. The destination is
// kept whole — an IP literal or a domain; the aggregator hashes it
// either way and it never leaves the node. Lines without an email
// (core-internal connections) and anything not "accepted" do not count.
func parseAccessLine(line string) (user, dst string, udp, ok bool) {
	i := strings.Index(line, " accepted ")
	if i < 0 {
		return "", "", false, false
	}
	rest := line[i+len(" accepted "):]
	sp := strings.IndexByte(rest, ' ')
	if sp < 0 {
		return "", "", false, false
	}
	network, addr, found := strings.Cut(rest[:sp], ":")
	if !found || network == "" {
		return "", "", false, false
	}
	dst = addr
	if host, _, err := net.SplitHostPort(addr); err == nil {
		dst = host
	}
	ei := strings.Index(rest, "email: ")
	if ei < 0 {
		return "", "", false, false
	}
	user = strings.TrimSpace(rest[ei+len("email: "):])
	if user == "" {
		return "", "", false, false
	}
	return user, dst, network == "udp", true
}
