package agent

import (
	"log/slog"
	"net"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/miekg/dns"
)

type fakeDNSWriter struct {
	addr net.Addr
	msg  *dns.Msg
}

func (f *fakeDNSWriter) LocalAddr() net.Addr         { return f.addr }
func (f *fakeDNSWriter) RemoteAddr() net.Addr        { return f.addr }
func (f *fakeDNSWriter) WriteMsg(m *dns.Msg) error   { f.msg = m; return nil }
func (f *fakeDNSWriter) Write(b []byte) (int, error) { return len(b), nil }
func (f *fakeDNSWriter) Close() error                { return nil }
func (f *fakeDNSWriter) TsigStatus() error           { return nil }
func (f *fakeDNSWriter) TsigTimersOnly(bool)         {}
func (f *fakeDNSWriter) Hijack()                     {}

func unlockTestManager() *unlockManager {
	m := newUnlockManager(slog.Default())
	m.cfg.Store(parseUnlockCfg(&model.UnlockBackendSpec{
		DNSPort:   1053,
		Domains:   model.AllUnlockDomains(nil),
		AllowFrom: []string{"203.0.113.0/24"},
	}))
	m.selfV4 = []net.IP{net.ParseIP("198.51.100.7")}
	return m
}

func dnsQuery(name string, qtype uint16) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	return m
}

func TestUnlockDNSAnswers(t *testing.T) {
	m := unlockTestManager()
	allowed := &net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: 5300}

	w := &fakeDNSWriter{addr: allowed}
	m.serveDNS(w, dnsQuery("www.netflix.com", dns.TypeA))
	if w.msg.Rcode != dns.RcodeSuccess || len(w.msg.Answer) != 1 {
		t.Fatalf("listed A: rcode %d answers %v", w.msg.Rcode, w.msg.Answer)
	}
	if a, ok := w.msg.Answer[0].(*dns.A); !ok || !a.A.Equal(net.ParseIP("198.51.100.7")) {
		t.Fatalf("answer %+v", w.msg.Answer[0])
	}

	// AAAA for a listed name with no v6: NODATA, not an error.
	w = &fakeDNSWriter{addr: allowed}
	m.serveDNS(w, dnsQuery("api.openai.com", dns.TypeAAAA))
	if w.msg.Rcode != dns.RcodeSuccess || len(w.msg.Answer) != 0 {
		t.Fatalf("AAAA nodata: rcode %d answers %v", w.msg.Rcode, w.msg.Answer)
	}

	// Unlisted name: REFUSED (never an open resolver).
	w = &fakeDNSWriter{addr: allowed}
	m.serveDNS(w, dnsQuery("example.com", dns.TypeA))
	if w.msg.Rcode != dns.RcodeRefused {
		t.Fatalf("unlisted rcode %d", w.msg.Rcode)
	}

	// Source outside the allow-list: REFUSED even for listed names.
	w = &fakeDNSWriter{addr: &net.UDPAddr{IP: net.ParseIP("192.0.2.55"), Port: 5300}}
	m.serveDNS(w, dnsQuery("www.netflix.com", dns.TypeA))
	if w.msg.Rcode != dns.RcodeRefused {
		t.Fatalf("stranger rcode %d", w.msg.Rcode)
	}
}

func TestUnlockCfgAllow(t *testing.T) {
	cfg := parseUnlockCfg(&model.UnlockBackendSpec{AllowFrom: []string{"203.0.113.9", "2001:db8::/32", "junk"}})
	if !cfg.allowed(net.ParseIP("203.0.113.9")) || cfg.allowed(net.ParseIP("203.0.113.10")) {
		t.Fatal("single-IP allow-list wrong")
	}
	if !cfg.allowed(net.ParseIP("2001:db8::5")) || cfg.allowed(net.ParseIP("2001:db9::5")) {
		t.Fatal("CIDR allow-list wrong")
	}
	if parseUnlockCfg(&model.UnlockBackendSpec{}).allowed(net.ParseIP("203.0.113.9")) {
		t.Fatal("empty allow-list must serve nobody")
	}
}

func TestHTTPHostParse(t *testing.T) {
	head := "GET http://www.youtube.com/ HTTP/1.1\r\nHost: www.youtube.com\r\nAccept: */*\r\n\r\n"
	if got := httpHost(head); got != "www.youtube.com" {
		t.Fatalf("host %q", got)
	}
	if got := httpHost("GET / HTTP/1.0\r\n\r\n"); got != "" {
		t.Fatalf("hostless %q", got)
	}
}
