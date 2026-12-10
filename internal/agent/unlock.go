package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/miekg/dns"
)

// DNS-unlock backend (design docs/design/dns-unlock.md): this node
// serves an SNI egress (443/80) and a steering DNS resolver for the
// panel's consumer nodes. Both surfaces are locked down by design:
// only allow-listed source IPs (the consumer nodes) may use them, and
// only the panel-issued unlock domains are answered / relayed — the
// backend never becomes an open proxy or an open resolver.

type unlockCfg struct {
	domains   []string
	allow     []net.IPNet
	version   string
	httpsPort int
	httpPort  int
}

func (c *unlockCfg) portFor(tls bool) int {
	if tls {
		return c.httpsPort
	}
	return c.httpPort
}

func parseUnlockCfg(spec *model.UnlockBackendSpec) *unlockCfg {
	cfg := &unlockCfg{domains: spec.Domains, version: spec.Version, httpsPort: spec.HTTPSPort, httpPort: spec.HTTPPort}
	if cfg.httpsPort <= 0 {
		cfg.httpsPort = 443
	}
	if cfg.httpPort <= 0 {
		cfg.httpPort = 80
	}
	for _, a := range spec.AllowFrom {
		if ip := net.ParseIP(a); ip != nil {
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			cfg.allow = append(cfg.allow, net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		if _, n, err := net.ParseCIDR(a); err == nil {
			cfg.allow = append(cfg.allow, *n)
		}
	}
	return cfg
}

func (c *unlockCfg) allowed(ip net.IP) bool {
	if c == nil || ip == nil {
		return false
	}
	for _, n := range c.allow {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

type unlockManager struct {
	log *slog.Logger
	cfg atomic.Pointer[unlockCfg]

	mu                          sync.Mutex
	proxy                       *unlockProxyListener
	bindFailed                  map[int]bool // egress ports another process owns (mux sharing candidates)
	shared                      map[int]bool // bind-failed ports currently carried by the mux hook
	hookShells                  map[int]*unlockListener
	lastBindErrs, lastOtherErrs int
	listeners                   map[int]*unlockListener // by port (80/443)
	dnsSrv                      map[string]*dns.Server  // "udp" / "tcp"
	dnsPort                     int

	selfMu    sync.Mutex
	selfV4    []net.IP
	selfV6    []net.IP
	selfAt    time.Time
	probeFunc func(network string) string // tests stub this

	rateMu sync.Mutex
	rate   map[string]*unlockRateWindow

	trafMu           sync.Mutex
	trafUp, trafDown int64
	trafSrc          map[string][2]int64
}

// addTraffic accumulates unlock byte counters overall and per
// source IP (capped; the panel attributes sources to consumers).
func (m *unlockManager) addTraffic(src string, up, down int64) {
	m.trafMu.Lock()
	defer m.trafMu.Unlock()
	m.trafUp += up
	m.trafDown += down
	if m.trafSrc == nil {
		m.trafSrc = map[string][2]int64{}
	}
	if _, ok := m.trafSrc[src]; ok || len(m.trafSrc) < 128 {
		cur := m.trafSrc[src]
		m.trafSrc[src] = [2]int64{cur[0] + up, cur[1] + down}
	}
}

func (m *unlockManager) trafficSnapshot() (int64, int64, map[string][2]int64) {
	m.trafMu.Lock()
	defer m.trafMu.Unlock()
	out := make(map[string][2]int64, len(m.trafSrc))
	for k, v := range m.trafSrc {
		out[k] = v
	}
	return m.trafUp, m.trafDown, out
}

// unlockCountingConn counts bytes through an unlock connection:
// reads are the consumer's upload, writes its download.
type unlockCountingConn struct {
	net.Conn
	mgr *unlockManager
	src string
}

func (c *unlockCountingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.mgr.addTraffic(c.src, int64(n), 0)
	}
	return n, err
}

func (c *unlockCountingConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.mgr.addTraffic(c.src, 0, int64(n))
	}
	return n, err
}

func (c *unlockCountingConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

type unlockRateWindow struct {
	start time.Time
	count int
}

func newUnlockManager(log *slog.Logger) *unlockManager {
	return &unlockManager{
		log:        log,
		bindFailed: map[int]bool{},
		listeners:  map[int]*unlockListener{},
		dnsSrv:     map[string]*dns.Server{},
		rate:       map[string]*unlockRateWindow{},
	}
}

// closeStale tears everything down when the next spec no longer wants
// this node as a backend (called before cores rebind, like the mux).
func (m *unlockManager) closeStale(next *model.NodeSpec) {
	if next != nil && next.Unlock != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.teardownLocked()
}

func (m *unlockManager) teardownLocked() {
	for p, l := range m.listeners {
		l.close()
		delete(m.listeners, p)
	}
	m.bindFailed = map[int]bool{}
	for net_, srv := range m.dnsSrv {
		_ = srv.Shutdown()
		delete(m.dnsSrv, net_)
	}
	if m.proxy != nil {
		_ = m.proxy.ln.Close()
		m.proxy = nil
	}
	m.dnsPort = 0
	m.cfg.Store(nil)
}

// sync reconciles listeners and the resolver with the spec: surviving
// pieces swap their config in place, new ones bind, stale ones close.
func (m *unlockManager) sync(spec *model.NodeSpec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if spec == nil || spec.Unlock == nil {
		m.teardownLocked()
		return nil
	}
	want := spec.Unlock
	m.lastBindErrs, m.lastOtherErrs = 0, 0
	if want.DNSPort <= 0 || want.DNSPort > 65535 {
		m.lastOtherErrs = 1
		return fmt.Errorf("unlock DNS port %d invalid", want.DNSPort)
	}
	cfg := parseUnlockCfg(want)
	m.cfg.Store(cfg)
	m.refreshSelfIPs()

	var errs []string
	// Egress listeners on 443 (TLS/SNI) and 80 (HTTP/Host).
	for _, port := range []int{cfg.httpsPort, cfg.httpPort} {
		if _, ok := m.listeners[port]; ok {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
		if err != nil {
			m.bindFailed[port] = true
			m.lastBindErrs++
			errs = append(errs, fmt.Sprintf("unlock egress listen :%d failed: %v", port, err))
			continue
		}
		delete(m.bindFailed, port)
		l := &unlockListener{port: port, ln: ln, mgr: m,
			sem: make(chan struct{}, muxMaxConns), conns: map[net.Conn]struct{}{}}
		m.listeners[port] = l
		go l.serve(m.log)
		m.log.Info("unlock egress listener up", "port", port)
	}
	// Steering resolver (UDP + TCP on the same port).
	if m.dnsPort != want.DNSPort {
		for net_, srv := range m.dnsSrv {
			_ = srv.Shutdown()
			delete(m.dnsSrv, net_)
		}
		m.dnsPort = want.DNSPort
	}
	for _, network := range []string{"udp", "tcp"} {
		if _, ok := m.dnsSrv[network]; ok {
			continue
		}
		srv := &dns.Server{Addr: net.JoinHostPort("", strconv.Itoa(want.DNSPort)), Net: network, Handler: dns.HandlerFunc(m.serveDNS)}
		m.dnsSrv[network] = srv
		go func() {
			if err := srv.ListenAndServe(); err != nil {
				m.log.Warn("unlock DNS listener failed", "network", network, "port", want.DNSPort, "err", err)
			}
		}()
		m.log.Info("unlock DNS listener up", "network", network, "port", want.DNSPort)
	}
	m.syncProxyLocked(want)
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// UnlockStatus is the backend listener health the panel polls.
type UnlockStatus struct {
	DNS       bool `json:"dns"`
	Egress443 bool `json:"egress443"`
	Egress80  bool `json:"egress80"`
	Shared443 bool `json:"shared443"`
	Shared80  bool `json:"shared80"`
	Proxy     bool `json:"proxy"`
	// Cumulative unlock traffic since agent start; the panel turns
	// consecutive snapshots into per-day usage.
	TrafUp   int64               `json:"trafUp"`
	TrafDown int64               `json:"trafDown"`
	Sources  map[string][2]int64 `json:"sources,omitempty"`
}

// status snapshots listener health; shared ports are bind-failed
// ports the mux splitter may be carrying for us (set by reconcile).
func (m *unlockManager) status() UnlockStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := UnlockStatus{DNS: len(m.dnsSrv) > 0}
	httpsPort, httpPort := 443, 80
	if cfg := m.cfg.Load(); cfg != nil {
		httpsPort, httpPort = cfg.httpsPort, cfg.httpPort
	}
	_, st.Egress443 = m.listeners[httpsPort]
	_, st.Egress80 = m.listeners[httpPort]
	st.Shared443 = m.bindFailed[httpsPort] && m.shared[httpsPort]
	st.Shared80 = m.bindFailed[httpPort] && m.shared[httpPort]
	st.Proxy = m.proxy != nil
	st.TrafUp, st.TrafDown, st.Sources = m.trafficSnapshot()
	return st
}

// bindFailuresOnly reports whether the last sync failed solely
// because egress ports were taken (the mux-sharing case).
func (m *unlockManager) bindFailuresOnly() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastBindErrs > 0 && m.lastOtherErrs == 0
}

// needsHook reports whether the egress for port failed to bind and
// should ride the mux listener on the same port.
func (m *unlockManager) needsHook(port int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bindFailed[port]
}

// noteShared records that the mux hook now carries a bind-failed port.
func (m *unlockManager) noteShared(port int, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shared == nil {
		m.shared = map[int]bool{}
	}
	m.shared[port] = on
}

// refreshSelfIPs re-probes the node's public egress addresses at most
// once per 10 minutes; the resolver answers with them.
func (m *unlockManager) refreshSelfIPs() {
	m.selfMu.Lock()
	defer m.selfMu.Unlock()
	if time.Since(m.selfAt) < 10*time.Minute && (len(m.selfV4) > 0 || len(m.selfV6) > 0) {
		return
	}
	probe := m.probeFunc
	if probe == nil {
		probe = func(network string) string {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if network == "tcp6" {
				return probeIP(ctx, "tcp6", defaultIPv6Echo)
			}
			return probeIP(ctx, "tcp4", defaultIPv4Echo)
		}
	}
	var v4, v6 []net.IP
	if ip := net.ParseIP(probe("tcp4")); ip != nil {
		v4 = []net.IP{ip}
	}
	if ip := net.ParseIP(probe("tcp6")); ip != nil {
		v6 = []net.IP{ip}
	}
	if len(v4) > 0 || len(v6) > 0 {
		m.selfV4, m.selfV6, m.selfAt = v4, v6, time.Now()
	}
}

func (m *unlockManager) selfIPs(qtype uint16) []net.IP {
	m.selfMu.Lock()
	defer m.selfMu.Unlock()
	if qtype == dns.TypeAAAA {
		return m.selfV6
	}
	return m.selfV4
}

// rateOK is a fixed-window limiter: at most 600 queries per source IP
// per minute — far above a consumer node's steering lookups, far below
// amplification-flood usefulness.
func (m *unlockManager) rateOK(ip string) bool {
	m.rateMu.Lock()
	defer m.rateMu.Unlock()
	now := time.Now()
	w, ok := m.rate[ip]
	if !ok || now.Sub(w.start) >= time.Minute {
		if len(m.rate) > 4096 {
			m.rate = map[string]*unlockRateWindow{}
		}
		m.rate[ip] = &unlockRateWindow{start: now, count: 1}
		return true
	}
	w.count++
	return w.count <= 600
}

// serveDNS answers unlock-listed names with the backend's own public
// IPs and refuses everything else (including allow-list misses).
func (m *unlockManager) serveDNS(w dns.ResponseWriter, r *dns.Msg) {
	cfg := m.cfg.Load()
	remote := w.RemoteAddr()
	var srcIP net.IP
	switch a := remote.(type) {
	case *net.UDPAddr:
		srcIP = a.IP
	case *net.TCPAddr:
		srcIP = a.IP
	}
	reply := new(dns.Msg)
	reply.SetReply(r)
	if cfg == nil || !cfg.allowed(srcIP) || !m.rateOK(srcIP.String()) || len(r.Question) != 1 {
		reply.Rcode = dns.RcodeRefused
		_ = w.WriteMsg(reply)
		return
	}
	q := r.Question[0]
	if !model.UnlockDomainMatch(cfg.domains, q.Name) {
		reply.Rcode = dns.RcodeRefused
		_ = w.WriteMsg(reply)
		return
	}
	if q.Qtype == dns.TypeA || q.Qtype == dns.TypeAAAA {
		ttl := uint32(60)
		for _, ip := range m.selfIPs(q.Qtype) {
			if q.Qtype == dns.TypeA && ip.To4() != nil {
				reply.Answer = append(reply.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl}, A: ip})
			}
			if q.Qtype == dns.TypeAAAA && ip.To4() == nil {
				reply.Answer = append(reply.Answer, &dns.AAAA{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: ttl}, AAAA: ip})
			}
		}
	}
	// Other qtypes for listed names: NOERROR with no records (NODATA),
	// so resolvers do not fall back to another path for the same name.
	_ = w.WriteMsg(reply)
}

// --- SNI egress listener -------------------------------------------------

type unlockListener struct {
	port int
	ln   net.Listener
	mgr  *unlockManager

	mu     sync.Mutex
	closed bool
	sem    chan struct{}
	conns  map[net.Conn]struct{}
}

func (l *unlockListener) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	conns := l.conns
	l.conns = map[net.Conn]struct{}{}
	l.mu.Unlock()
	_ = l.ln.Close()
	for c := range conns {
		_ = c.Close()
	}
}

func (l *unlockListener) track(c net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	l.conns[c] = struct{}{}
	return true
}

func (l *unlockListener) untrack(c net.Conn) {
	l.mu.Lock()
	delete(l.conns, c)
	l.mu.Unlock()
}

func (l *unlockListener) serve(log *slog.Logger) {
	var lastErrLog time.Time
	for {
		c, err := l.ln.Accept()
		if err != nil {
			l.mu.Lock()
			closed := l.closed
			l.mu.Unlock()
			if closed {
				return
			}
			if time.Since(lastErrLog) >= 10*time.Second {
				log.Warn("unlock accept failed, retrying", "port", l.port, "err", err)
				lastErrLog = time.Now()
			}
			time.Sleep(muxAcceptRetry)
			continue
		}
		select {
		case l.sem <- struct{}{}:
		default:
			_ = c.Close()
			continue
		}
		if !l.track(c) {
			<-l.sem
			_ = c.Close()
			continue
		}
		go func() {
			defer func() { <-l.sem }()
			defer l.untrack(c)
			l.handle(c, log)
		}()
	}
}

// handle routes one connection: allow-listed source, listed host only,
// then a guarded public dial to the host itself (the sniproxy move).
func (l *unlockListener) handle(client net.Conn, log *slog.Logger) {
	defer client.Close()
	cfg := l.mgr.cfg.Load()
	if cfg == nil {
		return
	}
	ip, ok := client.RemoteAddr().(*net.TCPAddr)
	if !ok || !cfg.allowed(ip.IP) {
		return
	}
	client = &unlockCountingConn{Conn: client, mgr: l.mgr, src: ip.IP.String()}
	_ = client.SetReadDeadline(time.Now().Add(muxHelloTimeout))
	host, prefix, isTLS, err := readClientHelloSNI(client)
	if err != nil {
		return
	}
	port := 80
	if isTLS {
		port = 443
	} else {
		// Plain HTTP: read the rest of the request head to find Host.
		head := prefix
		buf := make([]byte, 4096)
		for !strings.Contains(string(head), "\r\n\r\n") && len(head) < maxClientHello {
			n, rerr := client.Read(buf)
			if n > 0 {
				head = append(head, buf[:n]...)
			}
			if rerr != nil {
				break
			}
		}
		prefix = head
		host = httpHost(string(head))
	}
	_ = client.SetReadDeadline(time.Time{})
	if host == "" || !model.UnlockDomainMatch(cfg.domains, host) {
		return
	}
	l.proxyWithPrefix(client, host, prefix, port, log)
}

// proxyWithPrefix dials the host publicly and splices the streams;
// shared by the own listener path and the mux-hook path.
func (l *unlockListener) proxyWithPrefix(client net.Conn, host string, prefix []byte, port int, log *slog.Logger) {
	srv, err := dialPublicFallback(net.JoinHostPort(strings.ToLower(host), strconv.Itoa(port)), l.port, muxDialTimeout)
	if err != nil {
		log.Debug("unlock dial failed", "host", host, "err", err)
		return
	}
	defer srv.Close()
	l.mu.Lock()
	l.conns[srv] = struct{}{}
	l.mu.Unlock()
	defer l.untrack(srv)
	if len(prefix) > 0 {
		_ = srv.SetWriteDeadline(time.Now().Add(muxDialTimeout))
		_, werr := srv.Write(prefix)
		_ = srv.SetWriteDeadline(time.Time{})
		if werr != nil {
			return
		}
	}
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(srv, client)
	go cp(client, srv)
	<-done
}

// hook serves an unlock connection arriving through the mux splitter
// (the port was already taken by it). Mirrors handle()'s admission:
// allow-listed source and listed host only.
func (m *unlockManager) hook(client net.Conn, sni string, prefix []byte, isTLS bool) bool {
	cfg := m.cfg.Load()
	if cfg == nil {
		return false
	}
	ip, ok := client.RemoteAddr().(*net.TCPAddr)
	if !ok || !cfg.allowed(ip.IP) {
		return false
	}
	host := sni
	port := cfg.portFor(isTLS)
	if !isTLS {
		head := prefix
		buf := make([]byte, 4096)
		_ = client.SetReadDeadline(time.Now().Add(muxHelloTimeout))
		for !strings.Contains(string(head), "\r\n\r\n") && len(head) < maxClientHello {
			n, rerr := client.Read(buf)
			if n > 0 {
				head = append(head, buf[:n]...)
			}
			if rerr != nil {
				break
			}
		}
		_ = client.SetReadDeadline(time.Time{})
		prefix = head
		host = httpHost(string(head))
	}
	if host == "" || !model.UnlockDomainMatch(cfg.domains, host) {
		return false
	}
	client = &unlockCountingConn{Conn: client, mgr: m, src: ip.IP.String()}
	m.mu.Lock()
	l := m.listeners[port]
	if l == nil {
		// No own listener on this port (it is the mux's): splice through
		// a per-port shell that only borrows the proxy tail.
		if m.hookShells == nil {
			m.hookShells = map[int]*unlockListener{}
		}
		l = m.hookShells[port]
		if l == nil {
			l = &unlockListener{port: port, mgr: m, sem: make(chan struct{}, muxMaxConns), conns: map[net.Conn]struct{}{}}
			m.hookShells[port] = l
		}
	}
	m.mu.Unlock()
	l.proxyWithPrefix(client, host, prefix, port, m.log)
	return true
}

// httpHost extracts the Host header from a raw HTTP request head.
func httpHost(head string) string {
	for _, line := range strings.Split(head, "\r\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "host") {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
