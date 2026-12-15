package openvpn

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// scriptedMgmt is a management server the test drives step by
// step: it plays the feed events for client 1 (alice) on cue. It
// deliberately mimics the real daemon's connection model — ONE
// management client is served at a time and a second connection
// waits ungreeted in the backlog — because a permissive fake is
// what let the production bug through: the adapter used to dial a
// fresh connection for status polls and kills, which the real
// daemon starves for as long as the bytecount feed holds its
// connection, and it parsed a bytecount notification name the
// daemon never sends in server mode.
type scriptedMgmt struct {
	step chan string
	kill chan string
	gate chan struct{} // cap 1: one management client at a time
}

func startScriptedMgmt(t *testing.T, dir string) *scriptedMgmt {
	t.Helper()
	s := &scriptedMgmt{step: make(chan string), kill: make(chan string, 4), gate: make(chan struct{}, 1)}
	ln, err := net.Listen("unix", filepath.Join(dir, "mgmt.sock"))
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
			go s.handle(conn)
		}
	}()
	return s
}

type scriptedConn struct {
	conn net.Conn
	wmu  sync.Mutex
}

func (c *scriptedConn) write(s string) {
	c.wmu.Lock()
	_, _ = c.conn.Write([]byte(s))
	c.wmu.Unlock()
}

const scriptedStatus = "OpenVPN CLIENT LIST\n" +
	"Updated,2026-12-15 14:27:48\n" +
	"Common Name,Real Address,Bytes Received,Bytes Sent,Connected Since\n" +
	"alice,1.2.3.4:5000,111,222,2026-12-15 14:27:15\n" +
	"ROUTING TABLE\n" +
	"Virtual Address,Common Name,Real Address,Last Ref\n" +
	"10.11.0.2,alice,1.2.3.4:5000,2026-12-15 14:27:15\n" +
	"GLOBAL STATS\nMax bcast/mcast queue length,0\nEND\n"

func (s *scriptedMgmt) handle(conn net.Conn) {
	s.gate <- struct{}{} // a second client blocks here, ungreeted
	defer func() { <-s.gate }()
	defer conn.Close()
	sc := &scriptedConn{conn: conn}
	sc.write(">INFO:OpenVPN Management Interface Version 5 -- type 'help' for more info\n")
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch {
		case strings.HasPrefix(line, "bytecount"):
			sc.write("SUCCESS: bytecount interval changed\n")
			// Feed events are pushed on this same connection,
			// interleaved with any command replies.
			go func() {
				for ev := range s.step {
					if ev == "close" {
						return
					}
					sc.write(ev)
				}
			}()
		case strings.HasPrefix(line, "kill "):
			s.kill <- strings.TrimSpace(strings.TrimPrefix(line, "kill "))
			sc.write("SUCCESS: kill command issued\n")
		case strings.HasPrefix(line, "status"):
			sc.write(scriptedStatus)
		}
	}
}

const (
	evEstablished = ">CLIENT:ESTABLISHED,1,0\n>CLIENT:ENV,common_name=alice\n>CLIENT:ENV,END\n"
	evDisconnect  = ">CLIENT:DISCONNECT,1,0\n>CLIENT:ENV,bytes_in=350\n>CLIENT:ENV,bytes_out=560\n>CLIENT:ENV,common_name=alice\n>CLIENT:ENV,END\n"
)

func TestFeedMeteringAndKill(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	spec := ovpnSpec()
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	s := startScriptedMgmt(t, instDir)
	a.mu.Lock()
	inst := a.insts["ovpn-jp"]
	a.mu.Unlock()
	a.startFeed(inst)
	defer a.stopFeed(inst)

	ctx := context.Background()
	collect := func() (up, down int64) {
		ds, err := a.CollectTraffic(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			up += d.Up
			down += d.Down
		}
		return
	}
	waitLive := func() {
		t.Helper()
		for i := 0; i < 100; i++ {
			inst.meter.mu.Lock()
			live := inst.meter.live
			inst.meter.mu.Unlock()
			if live {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("feed never went live")
	}
	waitLive()

	s.step <- evEstablished
	s.step <- ">BYTECOUNT_CLI:1,100,200\n"
	time.Sleep(100 * time.Millisecond)
	if up, down := collect(); up != 0 || down != 0 {
		t.Fatalf("first collect must be baseline-only, got %d/%d", up, down)
	}
	s.step <- ">BYTECOUNT_CLI:1,300,500\n"
	time.Sleep(100 * time.Millisecond)
	if up, down := collect(); up != 200 || down != 300 {
		t.Fatalf("bytecount delta = %d/%d, want 200/300", up, down)
	}
	s.step <- evDisconnect
	time.Sleep(100 * time.Millisecond)
	if up, down := collect(); up != 50 || down != 60 {
		t.Fatalf("disconnect remainder = %d/%d, want 50/60", up, down)
	}

	if err := a.RemoveUsers(ctx, "", []string{"u1"}); err != nil {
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
	_ = os.Getenv
}

// TestOnlineIPsWhileFeedHoldsSocket is the regression test for the
// production outage behind this change: with the bytecount feed
// connected (the daemon's one management slot taken), the online
// view must still answer — by riding the feed's connection. Against
// a daemon-faithful fake (second connections starve), the old
// dial-per-poll OnlineIPs returns nothing here.
func TestOnlineIPsWhileFeedHoldsSocket(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(ovpnSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	startScriptedMgmt(t, instDir)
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
	ips, err := a.OnlineIPs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ips["u1"]) != 1 || ips["u1"][0] != "10.11.0.2" {
		t.Fatalf("online = %v, want u1 at 10.11.0.2 while the feed holds the socket", ips)
	}
}
