package openvpn

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Management interface client (design openvpn-module D3): one unix
// socket per daemon, line-based commands. The metering feed holds
// the one persistent connection (mgmtSession, in feed.go's loop);
// status polls and kill commands ride that same connection, and
// only fall back to a short-lived dial while the feed is down.
//
// The single-connection discipline is not a style choice: the real
// daemon serves ONE management client at a time. While a connection
// is held, further connections sit in the socket backlog and are
// never even greeted (verified against the pinned 2.6.22 build), so
// every extra dial starves — that is exactly how the online-session
// view and the kill path broke while the bytecount feed was up.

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

// parseStatus parses `status 1` reply lines: the CLIENT LIST gives
// per-CN byte counters, the ROUTING TABLE maps CNs to virtual
// addresses. The fixture in mgmt_test.go is a capture from the real
// 2.6.22 daemon, not a paraphrase.
func parseStatus(lines []string) []mgmtClientConn {
	var out []mgmtClientConn
	// byCN maps a Common Name to its index in out — NOT a pointer
	// into the slice: append may reallocate the backing array, and
	// a pointer taken before a later append keeps writing into the
	// orphaned copy, so the routing pass would silently lose the
	// virtual IP of every client but the last (found by the
	// multi-device e2e: with two clients connected, the first one
	// in the CLIENT LIST never got its virtual IP and vanished
	// from OnlineSessions / OnlineIPs).
	byCN := map[string]int{}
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
				byCN[f[0]] = len(out)
				out = append(out, mgmtClientConn{CN: f[0], RealAddr: f[1], BytesIn: rx, BytesOut: tx, Since: f[4]})
			}
		case "routing":
			if len(f) >= 2 && f[1] != "Common Name" {
				if idx, ok := byCN[f[1]]; ok {
					out[idx].VirtualIP = f[0]
				}
			}
		}
	}
	return out
}

func (c *mgmtClient) status() ([]mgmtClientConn, error) {
	lines, err := c.command("status 1", true)
	if err != nil {
		return nil, err
	}
	return parseStatus(lines), nil
}

// mgmtSession is the one persistent management connection to a
// daemon, owned by the metering feed. A read pump demultiplexes:
// lines starting with ">" are asynchronous notifications handed to
// the sink (bytecount / client events), everything else belongs to
// the in-flight command's reply. Commands are serialised — the
// protocol has no request IDs, so two in flight would interleave
// replies irreparably.
type mgmtSession struct {
	conn net.Conn
	done chan struct{}
	sink func(string)

	mu   sync.Mutex // serialises commands
	pmu  sync.Mutex // guards pend
	pend chan string
}

func dialSession(dir string, sink func(string)) (*mgmtSession, error) {
	conn, err := mgmtDial(filepath.Join(dir, "mgmt.sock"))
	if err != nil {
		return nil, err
	}
	s := &mgmtSession{conn: conn, done: make(chan struct{}), sink: sink}
	go s.pump()
	return s, nil
}

func (s *mgmtSession) pump() {
	defer close(s.done)
	defer func() {
		s.pmu.Lock()
		if s.pend != nil {
			close(s.pend)
			s.pend = nil
		}
		s.pmu.Unlock()
	}()
	r := bufio.NewReader(s.conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, ">") {
			// Async notification (the >INFO banner lands here too;
			// the sink ignores what it does not recognise).
			if s.sink != nil {
				s.sink(line)
			}
			continue
		}
		s.pmu.Lock()
		pend := s.pend
		s.pmu.Unlock()
		if pend != nil {
			// Never block the pump on a waiter that already gave
			// up; a dropped line corrupts at most that one reply,
			// whose waiter then fails on its own deadline.
			select {
			case pend <- line:
			default:
			}
		}
	}
}

// command runs one command on the shared connection and returns its
// reply lines (without the terminating END for multiline answers).
func (s *mgmtSession) command(cmd string, multiline bool) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pend := make(chan string, 1024)
	s.pmu.Lock()
	s.pend = pend
	s.pmu.Unlock()
	defer func() {
		s.pmu.Lock()
		if s.pend == pend {
			s.pend = nil
		}
		s.pmu.Unlock()
	}()
	if _, err := fmt.Fprintf(s.conn, "%s\n", cmd); err != nil {
		return nil, err
	}
	var lines []string
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-s.done:
			return lines, errors.New("openvpn mgmt: session closed")
		case <-timer.C:
			return lines, errors.New("openvpn mgmt: command timed out")
		case line, ok := <-pend:
			if !ok {
				return lines, errors.New("openvpn mgmt: session closed")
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
}

func (s *mgmtSession) close() { _ = s.conn.Close() }

// statusFor returns one instance's client list over the management
// channel: the feed's live session when there is one, a short-lived
// dial otherwise (the only state in which the socket is free).
func statusFor(inst *instance) ([]mgmtClientConn, error) {
	if sess := inst.session(); sess != nil {
		lines, err := sess.command("status 1", true)
		if err != nil {
			return nil, err
		}
		return parseStatus(lines), nil
	}
	c, err := dialMgmt(inst.dir)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return c.status()
}

// killFor issues a kill for one common name over the management
// channel, with the same session-first discipline as statusFor.
func killFor(inst *instance, cn string) ([]string, error) {
	if sess := inst.session(); sess != nil {
		return sess.command("kill "+cn, false)
	}
	c, err := dialMgmt(inst.dir)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return c.command("kill "+cn, false)
}

// OnlineIPs maps panel user IDs to connected clients' virtual IPs
// across all instances, via each daemon's management interface. A
// daemon that cannot be reached contributes nothing (best effort).
func (a *Adapter) OnlineIPs(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	for _, in := range insts {
		conns, err := statusFor(in)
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
