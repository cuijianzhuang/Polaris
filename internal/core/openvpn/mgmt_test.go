package openvpn

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// fakeMgmt serves one management socket with a canned status reply.
func fakeMgmt(t *testing.T, dir string) {
	t.Helper()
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
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = conn.Write([]byte(">INFO:OpenVPN Management Interface Version 5 -- type 'help' for more info\n"))
				r := bufio.NewReader(conn)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if strings.HasPrefix(line, "status") {
						_, _ = conn.Write([]byte("OpenVPN CLIENT LIST\n" +
							"Updated,2026-01-01 00:00:00\n" +
							"Common Name,Real Address,Bytes Received,Bytes Sent,Connected Since\n" +
							"alice,1.2.3.4:5000,111,222,2026-01-01 00:00:00\n" +
							"ROUTING TABLE\n" +
							"Virtual Address,Common Name,Real Address,Last Ref\n" +
							"10.11.0.2,alice,1.2.3.4:5000,2026-01-01 00:00:00\n" +
							"GLOBAL STATS\nMax bcast/mcast queue length,0\nEND\n"))
					}
				}
			}(conn)
		}
	}()
}

func TestOnlineIPsViaMgmt(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	if _, err := a.Render(ovpnSpec()); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	if err := os.MkdirAll(instDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeMgmt(t, instDir)
	ips, err := a.OnlineIPs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ips["u1"]) != 1 || ips["u1"][0] != "10.11.0.2" {
		t.Fatalf("online = %v, want u1 at 10.11.0.2", ips)
	}
}

// TestParseStatusRealCapture pins the parser to a byte-for-byte
// capture from the pinned OpenVPN 2.6.22 daemon (real client
// connected, cert-only auth), so a format drift in either the
// daemon or a paraphrased fixture breaks loudly here instead of
// silently emptying the online view in production.
func TestParseStatusRealCapture(t *testing.T) {
	lines := []string{
		"OpenVPN CLIENT LIST",
		"Updated,2026-12-15 14:27:48",
		"Common Name,Real Address,Bytes Received,Bytes Sent,Connected Since",
		"alice,127.0.0.1:35390,5296,4877,2026-12-15 14:27:15",
		"ROUTING TABLE",
		"Virtual Address,Common Name,Real Address,Last Ref",
		"10.12.0.2,alice,127.0.0.1:35390,2026-12-15 14:27:15",
		"GLOBAL STATS",
		"Max bcast/mcast queue length,1",
	}
	conns := parseStatus(lines)
	if len(conns) != 1 {
		t.Fatalf("conns = %v, want exactly alice", conns)
	}
	c := conns[0]
	if c.CN != "alice" || c.VirtualIP != "10.12.0.2" || c.BytesIn != 5296 || c.BytesOut != 4877 {
		t.Fatalf("conn = %+v, want alice at 10.12.0.2 with 5296/4877", c)
	}
}
