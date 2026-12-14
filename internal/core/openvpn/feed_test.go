package openvpn

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// scriptedMgmt is a management server the test drives step by step:
// it plays the feed events for client 1 (alice) on cue.
type scriptedMgmt struct {
	step chan string
	kill chan string
}

func startScriptedMgmt(t *testing.T, dir string) *scriptedMgmt {
	t.Helper()
	s := &scriptedMgmt{step: make(chan string), kill: make(chan string, 4)}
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

func (s *scriptedMgmt) handle(conn net.Conn) {
	defer conn.Close()
	_, _ = conn.Write([]byte(">INFO:OpenVPN Management Interface Version 5 -- type 'help' for more info\n"))
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch {
		case strings.HasPrefix(line, "bytecount"):
			for ev := range s.step {
				if ev == "close" {
					return
				}
				_, _ = conn.Write([]byte(ev))
			}
			return
		case strings.HasPrefix(line, "kill "):
			s.kill <- strings.TrimSpace(strings.TrimPrefix(line, "kill "))
			_, _ = conn.Write([]byte("SUCCESS: kill command issued\n"))
		case strings.HasPrefix(line, "status"):
			_, _ = conn.Write([]byte("OpenVPN CLIENT LIST\nUpdated,x\nCommon Name,Real Address,Bytes Received,Bytes Sent,Connected Since\nalice,1.2.3.4:1,0,0,x\nROUTING TABLE\nVirtual Address,Common Name,Real Address,Last Ref\n10.11.0.2,alice,1.2.3.4:1,x\nGLOBAL STATS\nEND\n"))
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
	s.step <- ">BYTECOUNT:1,100,200\n"
	time.Sleep(100 * time.Millisecond)
	if up, down := collect(); up != 0 || down != 0 {
		t.Fatalf("first collect must be baseline-only, got %d/%d", up, down)
	}
	s.step <- ">BYTECOUNT:1,300,500\n"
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
