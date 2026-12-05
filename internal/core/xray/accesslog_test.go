package xray

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

func TestParseAccessLine(t *testing.T) {
	cases := []struct {
		line    string
		user    string
		dst     string
		udp, ok bool
	}{
		{"2026/12/05 17:00:00 [Info] [12345678] 198.51.100.1:40000 accepted tcp:203.0.113.7:443 [vless-in >> direct] email: u-123", "u-123", "203.0.113.7", false, true},
		{"2026/12/05 17:00:01 [Info] [12345679] 198.51.100.1:40001 accepted udp:[2001:db8::53]:53 [vless-in >> direct] email: u-123", "u-123", "2001:db8::53", true, true},
		{"2026/12/05 17:00:02 [Info] [12345680] 198.51.100.2:40002 accepted tcp:cdn.example.com:443 [trojan-in >> direct] email: u-9", "u-9", "cdn.example.com", false, true},
		// Limiter re-entry carries the alias as its email; the agent
		// drops alias buckets at send time, as with OnlineIPs.
		{"2026/12/05 17:00:03 [Info] [12345681] 127.0.0.1:50000 accepted tcp:203.0.113.9:80 [polaris-limit-in >> direct] email: u-123#lim", "u-123#lim", "203.0.113.9", false, true},
		// No email: a core-internal connection, not a user's.
		{"2026/12/05 17:00:04 [Info] [12345682] 127.0.0.1:50001 accepted tcp:127.0.0.1:10085 [api >> api]", "", "", false, false},
		{"2026/12/05 17:00:05 [Info] [12345683] 198.51.100.3:40003 rejected tcp:203.0.113.7:443 [vless-in >> blocked] email: u-123", "", "", false, false},
		{"not a log line at all", "", "", false, false},
		{"", "", "", false, false},
	}
	for _, c := range cases {
		user, dst, udp, ok := parseAccessLine(c.line)
		if user != c.user || dst != c.dst || udp != c.udp || ok != c.ok {
			t.Errorf("parse(%q) = (%q, %q, %v, %v), want (%q, %q, %v, %v)",
				c.line, user, dst, udp, ok, c.user, c.dst, c.udp, c.ok)
		}
	}
}

const accessLine1 = "2026/12/05 17:00:00 [Info] [1] 198.51.100.1:40000 accepted tcp:203.0.113.7:443 [vless-in >> direct] email: u-1\n"
const accessLine2 = "2026/12/05 17:00:10 [Info] [2] 198.51.100.1:40001 accepted udp:203.0.113.8:53 [vless-in >> direct] email: u-1\n"

func newTestTailer(dir string, agg *core.DestAggregator, enabled *bool) *accessTailer {
	return &accessTailer{
		path: filepath.Join(dir, accessLogName), offsetPath: filepath.Join(dir, accessOffsetName),
		agg: agg, enabled: func() bool { return *enabled },
	}
}

// TestAccessTailerIncremental: appended lines are consumed once, the
// offset survives in its file (an agent restart resumes instead of
// recounting), and a truncated file restarts from its new beginning.
func TestAccessTailerIncremental(t *testing.T) {
	dir := t.TempDir()
	agg := core.NewDestAggregator()
	enabled := true
	tl := newTestTailer(dir, agg, &enabled)
	now := time.Now().UTC()
	if err := os.WriteFile(tl.path, []byte(accessLine1), 0o600); err != nil {
		t.Fatal(err)
	}
	tl.poll(now)
	f, _ := os.OpenFile(tl.path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(accessLine2)
	f.Close()
	tl.poll(now)
	out := agg.Drain(now.Add(2 * time.Hour))
	if len(out) != 1 || out[0].UserID != "u-1" || out[0].Connections != 2 || out[0].DistinctDstIPs != 2 || out[0].UDPConnections != 1 {
		t.Fatalf("after two polls: %+v", out)
	}
	// A fresh tailer over the same directory resumes at the persisted
	// offset: nothing is counted twice.
	tl2 := newTestTailer(dir, agg, &enabled)
	tl2.loadOffset()
	tl2.poll(now)
	if out := agg.Drain(now.Add(3 * time.Hour)); len(out) != 0 {
		t.Fatalf("recounted after restart: %+v", out)
	}
	// Truncated (rotated) file: smaller than the offset, so the tailer
	// starts over and reads the new content exactly once.
	if err := os.WriteFile(tl.path, []byte(accessLine1), 0o600); err != nil {
		t.Fatal(err)
	}
	tl2.poll(now)
	out = agg.Drain(now.Add(4 * time.Hour))
	if len(out) != 1 || out[0].Connections != 1 {
		t.Fatalf("after truncation: %+v", out)
	}
}

// TestAccessTailerDisabled: opted out means no parsing and no files
// left behind — the log holds destination plaintext.
func TestAccessTailerDisabled(t *testing.T) {
	dir := t.TempDir()
	agg := core.NewDestAggregator()
	enabled := false
	tl := newTestTailer(dir, agg, &enabled)
	now := time.Now().UTC()
	os.WriteFile(tl.path, []byte(accessLine1), 0o600)
	os.WriteFile(tl.offsetPath, []byte("42"), 0o600)
	tl.poll(now)
	if _, err := os.Stat(tl.path); !os.IsNotExist(err) {
		t.Fatal("disabled tailer left the access log behind")
	}
	if _, err := os.Stat(tl.offsetPath); !os.IsNotExist(err) {
		t.Fatal("disabled tailer left the offset file behind")
	}
	if out := agg.Drain(now.Add(2 * time.Hour)); len(out) != 0 {
		t.Fatalf("disabled tailer counted: %+v", out)
	}
}

// TestRenderAccessLogSwitch: the access path exists in the rendered
// config only when the node opted in; off is zero disk by construction.
func TestRenderAccessLogSwitch(t *testing.T) {
	a := New(core.Options{Version: "26.3.27", WorkDir: t.TempDir()})
	render := func(on bool) map[string]any {
		s := spec(t)
		s.XrayAccessLog = on
		cfg, err := a.Render(s)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(cfg, &m); err != nil {
			t.Fatal(err)
		}
		return m["log"].(map[string]any)
	}
	if _, ok := render(false)["access"]; ok {
		t.Fatal("access log rendered while the switch is off")
	}
	logCfg := render(true)
	if logCfg["access"] != a.accessLogPath() {
		t.Fatalf("access = %v, want %v", logCfg["access"], a.accessLogPath())
	}
	if !a.DestStatsEnabled() {
		t.Fatal("opted-in spec should report shape data enabled")
	}
	if got := a.Type(); got != model.CoreXray {
		t.Fatal(got)
	}
	if !strings.HasSuffix(a.accessLogPath(), accessLogName) {
		t.Fatal(a.accessLogPath())
	}
}
