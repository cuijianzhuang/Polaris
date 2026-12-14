package openvpn

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Management interface client (design openvpn-module D3): one unix
// socket per daemon, line-based commands. Batch 1 uses `status` for
// the online view; batch 2 adds bytecount events and kill.

type mgmtClient struct {
	conn net.Conn
	r    *bufio.Reader
}

var mgmtDial = func(path string) (net.Conn, error) {
	return net.DialTimeout("unix", path, 3*time.Second)
}

func dialMgmt(dir string) (*mgmtClient, error) {
	conn, err := mgmtDial(filepath.Join(dir, "mgmt.sock"))
	if err != nil {
		return nil, err
	}
	c := &mgmtClient{conn: conn, r: bufio.NewReader(conn)}
	// The server greets with a >INFO banner line.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.r.ReadString('\n'); err != nil {
		conn.Close()
		return nil, fmt.Errorf("openvpn mgmt: no banner: %w", err)
	}
	return c, nil
}

func (c *mgmtClient) close() { _ = c.conn.Close() }

// command sends a command and reads a status reply: lines up to "END"
// for multiline answers, or a single SUCCESS/ERROR line.
func (c *mgmtClient) command(cmd string, multiline bool) ([]string, error) {
	_ = c.conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(c.conn, "%s\n", cmd); err != nil {
		return nil, err
	}
	var lines []string
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return lines, err
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, ">") {
			continue // async notification, not part of the reply
		}
		if multiline {
			if line == "END" {
				return lines, nil
			}
			lines = append(lines, line)
			continue
		}
		return []string{line}, nil
	}
}

type mgmtClientConn struct {
	CN        string
	VirtualIP string
	RealAddr  string
	BytesIn   uint64
	BytesOut  uint64
	Since     string
}

// status parses `status 1` output: the CLIENT LIST gives per-CN byte
// counters, the ROUTING TABLE maps CNs to virtual addresses.
func (c *mgmtClient) status() ([]mgmtClientConn, error) {
	lines, err := c.command("status 1", true)
	if err != nil {
		return nil, err
	}
	var out []mgmtClientConn
	byCN := map[string]*mgmtClientConn{}
	section := ""
	for _, line := range lines {
		switch line {
		case "OpenVPN CLIENT LIST":
			section = "clients"
			continue
		case "ROUTING TABLE":
			section = "routing"
			continue
		case "GLOBAL STATS":
			section = ""
			continue
		}
		f := strings.Split(line, ",")
		switch section {
		case "clients":
			if len(f) >= 5 && f[0] != "Common Name" && !strings.HasPrefix(line, "Updated") {
				rx, _ := strconv.ParseUint(f[2], 10, 64)
				tx, _ := strconv.ParseUint(f[3], 10, 64)
				cc := mgmtClientConn{CN: f[0], RealAddr: f[1], BytesIn: rx, BytesOut: tx, Since: f[4]}
				out = append(out, cc)
				byCN[cc.CN] = &out[len(out)-1]
			}
		case "routing":
			if len(f) >= 2 && f[1] != "Common Name" {
				if cc, ok := byCN[f[1]]; ok {
					cc.VirtualIP = f[0]
				}
			}
		}
	}
	return out, nil
}

// OnlineIPs maps panel user IDs to connected clients' virtual IPs
// across all instances, via each daemon's management socket. A daemon
// that cannot be reached contributes nothing (best effort).
func (a *Adapter) OnlineIPs(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	for _, in := range insts {
		c, err := dialMgmt(in.dir)
		if err != nil {
			continue
		}
		conns, err := c.status()
		c.close()
		if err != nil {
			continue
		}
		for _, cc := range conns {
			uid := in.users[cc.CN]
			if uid == "" || cc.VirtualIP == "" {
				continue
			}
			out[uid] = append(out[uid], cc.VirtualIP)
		}
	}
	return out, nil
}
