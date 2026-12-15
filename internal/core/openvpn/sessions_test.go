package openvpn

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// Rich session rows: the management status fields the old OnlineIPs
// path discarded (real address, byte counters, connect time) must
// survive, attributed to the panel user and inbound ids.
func TestOnlineSessionsRich(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(ovpnSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	s := startScriptedMgmt(t, instDir)
	_ = s

	sessions, err := a.OnlineSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %+v, want exactly alice", sessions)
	}
	sess := sessions[0]
	if sess.UserID != "u1" || sess.InboundID != "i1" || sess.CN != "alice" {
		t.Fatalf("session identity = %+v", sess)
	}
	if sess.VirtualIP != "10.11.0.2" || sess.RealAddr != "1.2.3.4:5000" {
		t.Fatalf("session addresses = %+v", sess)
	}
	if sess.BytesIn != 111 || sess.BytesOut != 222 {
		t.Fatalf("session bytes = %+v, want 111/222", sess)
	}
	if sess.ConnectedSince == 0 {
		t.Fatal("session ConnectedSince not parsed from the daemon stamp")
	}
	if got := time.Unix(sess.ConnectedSince, 0).Format("2006-01-02 15:04:05"); got != "2026-12-15 14:27:15" {
		t.Fatalf("ConnectedSince = %s, want the status stamp 2026-12-15 14:27:15", got)
	}
}

// Single-session kill: the named (inbound, CN) reaches the daemon;
// an unknown CN or inbound reports ErrOVPNSessionNotFound so the
// panel never claims a disconnect that did not happen.
func TestKillOVPNSession(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(ovpnSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	s := startScriptedMgmt(t, instDir)

	ctx := context.Background()
	if err := a.KillOVPNSession(ctx, "i1", "alice"); err != nil {
		t.Fatal(err)
	}
	select {
	case cn := <-s.kill:
		if cn != "alice" {
			t.Fatalf("killed %q, want alice", cn)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no kill received")
	}
	if err := a.KillOVPNSession(ctx, "i1", "mallory"); !errors.Is(err, core.ErrOVPNSessionNotFound) {
		t.Fatalf("unknown CN kill = %v, want ErrOVPNSessionNotFound", err)
	}
	if err := a.KillOVPNSession(ctx, "no-such-inbound", "alice"); !errors.Is(err, core.ErrOVPNSessionNotFound) {
		t.Fatalf("unknown inbound kill = %v, want ErrOVPNSessionNotFound", err)
	}
}

func TestParseSince(t *testing.T) {
	if got := parseSince("2026-12-15 14:27:15"); got == 0 {
		t.Fatal("valid stamp parsed to 0")
	}
	if got := parseSince("garbage"); got != 0 {
		t.Fatalf("garbage stamp = %d, want 0", got)
	}
	if got := parseSince(""); got != 0 {
		t.Fatalf("empty stamp = %d, want 0", got)
	}
}
