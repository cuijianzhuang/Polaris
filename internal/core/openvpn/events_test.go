package openvpn

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// The feed's ESTABLISHED notification becomes a connect event on
// the SAME management session that meters traffic (no second
// dial), carrying the source and virtual IPs. A DISCONNECT
// notification — which the real daemon only emits under
// --management-client-auth, an option Polaris does not use — must
// NOT also produce an event: disconnects have exactly one source,
// the client-disconnect hook log (TestDisconnectHookDrain), so the
// two can never double-record.
func TestFeedEventsDrain(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(ovpnSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	s := startScriptedMgmt(t, instDir)
	a.mu.Lock()
	inst := a.insts["ovpn-jp"]
	a.mu.Unlock()
	a.startFeed(inst)
	defer a.stopFeed(inst)
	for i := 0; i < 100; i++ {
		inst.meter.mu.Lock()
		live := inst.meter.live
		inst.meter.mu.Unlock()
		if live {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	s.step <- ">CLIENT:ESTABLISHED,1\n" +
		">CLIENT:ENV,common_name=alice\n" +
		">CLIENT:ENV,untrusted_ip=1.2.3.4\n" +
		">CLIENT:ENV,untrusted_port=5000\n" +
		">CLIENT:ENV,ifconfig_pool_remote_ip=10.11.0.2\n" +
		">CLIENT:ENV,END\n"
	s.step <- ">CLIENT:DISCONNECT,1\n" +
		">CLIENT:ENV,common_name=alice\n" +
		">CLIENT:ENV,bytes_in=350\n" +
		">CLIENT:ENV,bytes_out=560\n" +
		">CLIENT:ENV,untrusted_ip=1.2.3.4\n" +
		">CLIENT:ENV,ifconfig_pool_remote_ip=10.11.0.2\n" +
		">CLIENT:ENV,END\n"
	deadline := time.Now().Add(5 * time.Second)
	var evs []model.OVPNEvent
	for time.Now().Before(deadline) && len(evs) < 1 {
		evs = append(evs, a.DrainOVPNEvents()...)
		if len(evs) < 1 {
			time.Sleep(50 * time.Millisecond)
		}
	}
	// Give the DISCONNECT notification time to (not) land, then
	// drain once more: exactly one event, the connect.
	time.Sleep(200 * time.Millisecond)
	evs = append(evs, a.DrainOVPNEvents()...)
	if len(evs) != 1 {
		t.Fatalf("events = %+v, want exactly the connect", evs)
	}
	c := evs[0]
	if c.Kind != model.OVPNEventConnect || c.CN != "alice" || c.UserID != "u1" || c.InboundID != "i1" ||
		c.RemoteIP != "1.2.3.4" || c.VirtualIP != "10.11.0.2" {
		t.Fatalf("connect event = %+v", c)
	}
	if got := a.DrainOVPNEvents(); len(got) != 0 {
		t.Fatalf("second drain = %+v, want empty", got)
	}
}

// The client-disconnect hook log is the disconnect source: lines
// become events with the daemon's final byte counters, consumed
// exactly once.
func TestDisconnectHookDrain(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(ovpnSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	// The rendered config must wire the hook for every mode.
	conf, err := os.ReadFile(filepath.Join(instDir, "server.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "client-disconnect "+filepath.Join(instDir, "disconnect.sh")) {
		t.Fatalf("server.conf does not wire client-disconnect:\n%s", conf)
	}
	path := filepath.Join(instDir, disconnectsName)
	if err := os.WriteFile(path, []byte("1797496000\talice\t1.2.3.4\t10.11.0.2\t350\t560\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evs := a.DrainOVPNEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %+v, want one disconnect", evs)
	}
	d := evs[0]
	if d.Kind != model.OVPNEventDisconnect || d.CN != "alice" || d.UserID != "u1" || d.InboundID != "i1" ||
		d.RemoteIP != "1.2.3.4" || d.VirtualIP != "10.11.0.2" || d.BytesIn != 350 || d.BytesOut != 560 ||
		d.At.Unix() != 1797496000 {
		t.Fatalf("disconnect event = %+v", d)
	}
	if got := a.DrainOVPNEvents(); len(got) != 0 {
		t.Fatalf("second drain = %+v, want empty", got)
	}

	// Run the rendered hook the way the daemon does (environment
	// variables, no arguments that matter): it appends exactly one
	// well-formed line and exits 0.
	cmd := exec.Command("sh", filepath.Join(instDir, "disconnect.sh"))
	cmd.Env = append(os.Environ(),
		"common_name=alice", "untrusted_ip=5.6.7.8", "ifconfig_pool_remote_ip=10.11.0.3",
		"bytes_received=100", "bytes_sent=200")
	if err := cmd.Run(); err != nil {
		t.Fatalf("disconnect hook: %v", err)
	}
	evs = a.DrainOVPNEvents()
	if len(evs) != 1 || evs[0].RemoteIP != "5.6.7.8" || evs[0].VirtualIP != "10.11.0.3" ||
		evs[0].BytesIn != 100 || evs[0].BytesOut != 200 {
		t.Fatalf("hook-produced events = %+v", evs)
	}
}

func certpassSpec() *model.NodeSpec {
	spec := ovpnSpec()
	spec.Inbounds[0].Protocol.OVPNMode = "certpass"
	spec.Inbounds[0].Users[0].VPNPassword = "secret-1"
	return spec
}

// The auth hook's failure log is the auth_failed source: complete
// lines become events (attempted username wins as CN), partial
// lines wait for their newline, and consumed lines never replay.
func TestAuthFailureFileDrain(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(certpassSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	path := filepath.Join(instDir, authFailuresName)
	line1 := "1797495000\talice\talice\t9.9.9.9\n"
	line2 := "1797495060\tmallory\tmallory\t8.8.8.8\n"
	if err := os.WriteFile(path, []byte(line1+line2[:10]), 0o600); err != nil {
		t.Fatal(err)
	}
	evs := a.DrainOVPNEvents()
	if len(evs) != 1 || evs[0].Kind != model.OVPNEventAuthFailed || evs[0].CN != "alice" ||
		evs[0].UserID != "u1" || evs[0].RemoteIP != "9.9.9.9" || evs[0].InboundID != "i1" ||
		evs[0].At.Unix() != 1797495000 {
		t.Fatalf("first drain = %+v", evs)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line2[10:]); err != nil {
		t.Fatal(err)
	}
	f.Close()
	evs = a.DrainOVPNEvents()
	if len(evs) != 1 || evs[0].CN != "mallory" || evs[0].UserID != "" || evs[0].RemoteIP != "8.8.8.8" {
		t.Fatalf("second drain = %+v, want mallory unattributed", evs)
	}
	if got := a.DrainOVPNEvents(); len(got) != 0 {
		t.Fatalf("third drain = %+v, want empty", got)
	}
}

// The rendered auth.sh must keep verifying exactly as before AND
// record failures: run the real script the way the daemon does
// (via-file argument, hook environment) for a wrong password, a
// CN/username mismatch and the correct password.
func TestAuthScriptRecordsFailures(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(certpassSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	script := filepath.Join(instDir, "auth.sh")
	run := func(user, pass, cn, ip string) error {
		cred := filepath.Join(dir, "cred.txt")
		if err := os.WriteFile(cred, []byte(user+"\n"+pass+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", script, cred)
		cmd.Env = append(os.Environ(), "common_name="+cn, "untrusted_ip="+ip)
		return cmd.Run()
	}
	failures := func() string {
		raw, _ := os.ReadFile(filepath.Join(instDir, authFailuresName))
		return string(raw)
	}
	if err := run("alice", "wrong", "alice", "1.2.3.4"); err == nil {
		t.Fatal("wrong password accepted")
	}
	got := failures()
	if !strings.Contains(got, "\talice\talice\t1.2.3.4\n") {
		t.Fatalf("failure log = %q, want alice's failed attempt with source IP", got)
	}
	if err := run("alice", "secret-1", "alice", "1.2.3.4"); err != nil {
		t.Fatalf("correct password rejected: %v", err)
	}
	if n := strings.Count(failures(), "\n"); n != 1 {
		t.Fatalf("failure log lines = %d after a success, want 1", n)
	}
	if err := run("alice", "secret-1", "bob", "5.6.7.8"); err == nil {
		t.Fatal("CN mismatch accepted")
	}
	if !strings.Contains(failures(), "\talice\tbob\t5.6.7.8\n") {
		t.Fatalf("failure log = %q, want the CN-mismatch attempt recorded", failures())
	}
}
