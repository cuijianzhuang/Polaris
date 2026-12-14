package strongswan

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeCharon is a minimal VICI server speaking just enough of the
// protocol to exercise the client: event registration, list-sas with
// mutable counters, and terminate recording.
type fakeCharon struct {
	mu         sync.Mutex
	bytesIn    uint64
	bytesOut   uint64
	terminated []string
	serve      bool
}

func (f *fakeCharon) saEvent() []byte {
	var b viciBuild
	b.sectionStart("ikev2-jp")
	b.kv("uniqueid", "1")
	b.kv("version", "2")
	b.kv("state", "ESTABLISHED")
	b.kv("remote-host", "1.2.3.4")
	b.kv("remote-eap-id", "alice")
	b.list("remote-vips", []string{"10.9.0.2"})
	b.sectionStart("child-sas")
	b.sectionStart("net")
	b.kv("reqid", "5")
	b.kv("state", "INSTALLED")
	b.kv("mode", "TUNNEL")
	b.kv("bytes-in", strconv.FormatUint(f.bytesIn, 10))
	b.kv("bytes-out", strconv.FormatUint(f.bytesOut, 10))
	b.sectionEnd()
	b.sectionEnd()
	b.sectionEnd()
	return b.buf
}

func (f *fakeCharon) handle(conn net.Conn) {
	defer conn.Close()
	c := &viciClient{conn: conn}
	for {
		ptype, name, payload, err := c.readPacket()
		if err != nil {
			return
		}
		switch {
		case ptype == viciEventRegister:
			_ = c.writePacket(viciEventConfirm, "", nil)
		case ptype == viciEventUnregister:
			// no reply
		case ptype == viciCmdRequest && name == "list-sas":
			f.mu.Lock()
			serve := f.serve
			f.mu.Unlock()
			if serve {
				_ = c.writePacket(viciEvent, "list-sa", f.saEvent())
			}
			var b viciBuild
			b.kv("success", "yes")
			_ = c.writePacket(viciCmdResponse, "", b.buf)
		case ptype == viciCmdRequest && name == "terminate":
			msg, err := parseVICIMsg(payload)
			if err == nil {
				f.mu.Lock()
				f.terminated = append(f.terminated, msg.get("ike-id"))
				f.mu.Unlock()
			}
			var b viciBuild
			b.kv("success", "yes")
			_ = c.writePacket(viciCmdResponse, "", b.buf)
		}
	}
}

func startFakeCharon(t *testing.T) *fakeCharon {
	t.Helper()
	f := &fakeCharon{bytesIn: 1000, bytesOut: 2000, serve: true}
	sock := filepath.Join(t.TempDir(), "charon.vici")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(conn)
		}
	}()
	old := viciSocketPath
	viciSocketPath = sock
	t.Cleanup(func() { viciSocketPath = old })
	return f
}

func TestMeteringEndToEnd(t *testing.T) {
	f := startFakeCharon(t)
	o := testOpts(t)
	a := New(o)
	if _, err := a.Render(ikeSpec()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// First collection only establishes baselines.
	ds, err := a.CollectTraffic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 0 {
		t.Fatalf("first collect must be baseline-only, got %v", ds)
	}

	f.mu.Lock()
	f.bytesIn, f.bytesOut = 1500, 2600
	f.mu.Unlock()
	ds, err = a.CollectTraffic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 1 || ds[0].UserID != "u1" || ds[0].Up != 500 || ds[0].Down != 600 {
		t.Fatalf("deltas = %v, want u1 +500/+600", ds)
	}

	ips, err := a.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips["u1"]) != 1 || ips["u1"][0] != "10.9.0.2" {
		t.Fatalf("online = %v", ips)
	}

	if err := a.RemoveUsers(ctx, "", []string{"u1"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	term := append([]string(nil), f.terminated...)
	f.mu.Unlock()
	if len(term) != 1 || term[0] != "1" {
		t.Fatalf("terminated = %v, want SA 1", term)
	}
}

func TestMeteringPPPSpool(t *testing.T) {
	o := testOpts(t)
	a := New(o)
	chap := filepath.Join(t.TempDir(), "chap-secrets")
	oldChap, oldEtc := chapSecretsPath, pppEtcDir
	chapSecretsPath, pppEtcDir = chap, filepath.Join(t.TempDir(), "ppp")
	t.Cleanup(func() { chapSecretsPath, pppEtcDir = oldChap, oldEtc })
	if _, err := a.Render(l2tpSpec()); err != nil {
		t.Fatal(err)
	}
	// The render installed the hooks with this workdir baked in.
	hook, err := os.ReadFile(filepath.Join(pppEtcDir, "ip-down.d", "polaris-l2tp"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hook), filepath.Join(o.WorkDir, "ppp-traffic.log")) {
		t.Fatalf("hook missing spool path:\n%s", hook)
	}
	// A finished session's spool line and a live session file.
	if err := os.WriteFile(filepath.Join(o.WorkDir, "ppp-traffic.log"), []byte("alice 300 400\nmallory 9 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(o.WorkDir, "ppp-sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "alice"), []byte("10.10.0.2"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ds, err := a.CollectTraffic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 1 || ds[0].UserID != "u1" || ds[0].Up != 300 || ds[0].Down != 400 {
		t.Fatalf("ppp deltas = %v, want u1 +300/+400 (unknown users dropped)", ds)
	}
	ips, err := a.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips["u1"]) != 1 || ips["u1"][0] != "10.10.0.2" {
		t.Fatalf("ppp online = %v", ips)
	}
}
