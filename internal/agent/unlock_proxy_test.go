package agent

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"golang.org/x/net/proxy"
)

func TestUnlockProxyAuthAndGuard(t *testing.T) {
	m := newUnlockManager(slog.New(slog.NewTextHandler(io.Discard, nil)))
	port := freePort(t)
	dnsPort := freePort(t)
	spec := &model.NodeSpec{NodeID: "n1", Unlock: &model.UnlockBackendSpec{
		DNSPort: dnsPort, Domains: []string{"netflix.com"},
		AllowFrom: []string{"127.0.0.1"},
		ProxyPort: port, ProxyUser: "polaris", ProxyPass: "secret",
	}}
	_ = m.sync(spec) // egress binds may fail in the sandbox; proxy is independent
	defer m.sync(nil)
	if m.proxy == nil {
		t.Fatal("proxy listener not started")
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	// Wrong password: auth rejected, dial fails.
	bad, err := proxy.SOCKS5("tcp", addr, &proxy.Auth{User: "polaris", Password: "wrong"}, &net.Dialer{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Dial("tcp", "127.0.0.1:9"); err == nil {
		t.Fatal("wrong password dial succeeded")
	}
	// Right password, loopback target: the guarded dial refuses
	// (only public targets may be dialed).
	good, err := proxy.SOCKS5("tcp", addr, &proxy.Auth{User: "polaris", Password: "secret"}, &net.Dialer{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := good.Dial("tcp", "127.0.0.1:9"); err == nil {
		t.Fatal("loopback target dial succeeded; guard broken")
	}
	// Source not allow-listed: rebuild with a foreign allow-list.
	m2 := newUnlockManager(slog.New(slog.NewTextHandler(io.Discard, nil)))
	spec2 := &model.NodeSpec{NodeID: "n1", Unlock: &model.UnlockBackendSpec{
		DNSPort: dnsPort, Domains: []string{"netflix.com"},
		AllowFrom: []string{"203.0.113.9"},
		ProxyPort: port, ProxyUser: "polaris", ProxyPass: "secret",
	}}
	// Port is held by m; use a fresh port for m2.
	spec2.Unlock.ProxyPort = freePort(t)
	_ = m2.sync(spec2)
	defer m2.sync(nil)
	d, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", spec2.Unlock.ProxyPort), &proxy.Auth{User: "polaris", Password: "secret"}, &net.Dialer{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Dial("tcp", "127.0.0.1:9"); err == nil {
		t.Fatal("non-allowlisted source dialed")
	}
}

func TestUnlockProxyTrafficCounted(t *testing.T) {
	m := newUnlockManager(slog.New(slog.NewTextHandler(io.Discard, nil)))
	port := freePort(t)
	spec := &model.NodeSpec{NodeID: "n1", Unlock: &model.UnlockBackendSpec{
		DNSPort: freePort(t), Domains: []string{"netflix.com"},
		AllowFrom: []string{"127.0.0.1"},
		ProxyPort: port, ProxyUser: "polaris", ProxyPass: "secret",
	}}
	_ = m.sync(spec)
	defer m.sync(nil)
	d, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", port), &proxy.Auth{User: "polaris", Password: "secret"}, &net.Dialer{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = d.Dial("tcp", "127.0.0.1:9") // guard refuses; handshake bytes still counted
	up, down, srcs := m.trafficSnapshot()
	if up == 0 || down == 0 {
		t.Fatalf("traffic not counted up=%d down=%d", up, down)
	}
	if _, ok := srcs["127.0.0.1"]; !ok {
		t.Fatalf("source attribution missing %v", srcs)
	}
	st := m.status()
	if st.TrafUp != up || st.TrafDown != down {
		t.Fatalf("status traffic %d/%d vs %d/%d", st.TrafUp, st.TrafDown, up, down)
	}
}
