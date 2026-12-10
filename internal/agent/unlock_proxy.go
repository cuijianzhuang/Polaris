package agent

import (
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Agent-hosted SOCKS5 server for proxy-mode unlock consumers
// (design appendix 5). The backend needs no free 443/80 and no core
// inbound: consumer cores point a socks outbound at this listener
// and their streaming traffic egresses from the backend. Access is
// triple-gated: source allow-list (same list as the DNS mode),
// username/password auth, and a guarded public dial for targets.

type unlockProxyListener struct {
	ln  net.Listener
	cfg *model.UnlockBackendSpec
	mgr *unlockManager
}

// syncProxyLocked reconciles the SOCKS listener; caller holds m.mu.
func (m *unlockManager) syncProxyLocked(spec *model.UnlockBackendSpec) {
	want := spec != nil && spec.ProxyPort > 0
	if m.proxy != nil && (!want || m.proxy.cfg.ProxyPort != spec.ProxyPort) {
		_ = m.proxy.ln.Close()
		m.proxy = nil
	}
	if !want || m.proxy != nil {
		if m.proxy != nil {
			m.proxy.cfg = spec // refresh creds/allow-list in place
		}
		return
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(spec.ProxyPort)))
	if err != nil {
		m.log.Warn("unlock proxy listen failed", "port", spec.ProxyPort, "err", err)
		return
	}
	m.proxy = &unlockProxyListener{ln: ln, cfg: spec, mgr: m}
	go m.proxy.serve()
	m.log.Info("unlock proxy listener up", "port", spec.ProxyPort)
}

func (l *unlockProxyListener) serve() {
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return
		}
		go l.handle(c)
	}
}

func (l *unlockProxyListener) allowed(ip net.IP) bool {
	cfg := l.mgr.cfg.Load()
	return cfg != nil && cfg.allowed(ip)
}

func (l *unlockProxyListener) handle(client net.Conn) {
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(muxHelloTimeout))
	ip, ok := client.RemoteAddr().(*net.TCPAddr)
	if !ok || !l.allowed(ip.IP) {
		return
	}
	client = &unlockCountingConn{Conn: client, mgr: l.mgr, src: ip.IP.String()}
	head := make([]byte, 2)
	if _, err := io.ReadFull(client, head); err != nil || head[0] != 0x05 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	hasAuth := false
	for _, m := range methods {
		if m == 0x02 {
			hasAuth = true
		}
	}
	if !hasAuth {
		_, _ = client.Write([]byte{0x05, 0xFF})
		return
	}
	if _, err := client.Write([]byte{0x05, 0x02}); err != nil {
		return
	}
	// RFC 1929 username/password auth.
	ab := make([]byte, 1)
	if _, err := io.ReadFull(client, ab); err != nil || ab[0] != 0x01 {
		return
	}
	ulen := make([]byte, 1)
	if _, err := io.ReadFull(client, ulen); err != nil {
		return
	}
	uname := make([]byte, int(ulen[0]))
	if _, err := io.ReadFull(client, uname); err != nil {
		return
	}
	plen := make([]byte, 1)
	if _, err := io.ReadFull(client, plen); err != nil {
		return
	}
	pass := make([]byte, int(plen[0]))
	if _, err := io.ReadFull(client, pass); err != nil {
		return
	}
	if string(uname) != l.cfg.ProxyUser || string(pass) != l.cfg.ProxyPass {
		_, _ = client.Write([]byte{0x01, 0x01})
		return
	}
	if _, err := client.Write([]byte{0x01, 0x00}); err != nil {
		return
	}
	// Request: VER CMD RSV ATYP.
	req := make([]byte, 4)
	if _, err := io.ReadFull(client, req); err != nil || req[0] != 0x05 {
		return
	}
	if req[1] != 0x01 { // CONNECT only
		_, _ = client.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	var host string
	switch req[3] {
	case 0x01:
		b := make([]byte, 4)
		if _, err := io.ReadFull(client, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(client, lb); err != nil {
			return
		}
		b := make([]byte, int(lb[0]))
		if _, err := io.ReadFull(client, b); err != nil {
			return
		}
		host = string(b)
	case 0x04:
		b := make([]byte, 16)
		if _, err := io.ReadFull(client, b); err != nil {
			return
		}
		host = net.IP(b).String()
	default:
		_, _ = client.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(client, pb); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(pb))
	_ = client.SetReadDeadline(time.Time{})
	srv, err := dialPublicFallback(net.JoinHostPort(host, strconv.Itoa(port)), l.cfg.ProxyPort, muxDialTimeout)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer srv.Close()
	if _, err := client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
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
