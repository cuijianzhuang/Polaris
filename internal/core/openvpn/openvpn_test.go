package openvpn

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

func ovpnSpec() *model.NodeSpec {
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i1", Tag: "ovpn-jp", Core: model.CoreOpenVPN, Enabled: true, Port: 1194,
			Protocol: model.ProtocolSpec{
				Type: model.ProtoOpenVPN, VPNPoolV4: "10.11.0.0/24",
				VPNDNS: []string{"1.1.1.1"}, OVPNRedirectGW: true,
				OVPNRoutes: []string{"192.168.0.0/24"}, OVPNMaxClients: 50,
				OVPNTLSServerKey: "SERVERKEY",
			},
			Security: model.SecuritySpec{CACertPEM: "CA", CertPEM: "SRVCERT", KeyPEM: "SRVKEY", CRLPEM: "CRL"},
			Users:    []model.User{{ID: "u1", VPNUsername: "alice"}},
		}},
	}
}

// TestStartPreconditions: a missing tun device must fail Start with
// an explicit, actionable error instead of the daemon's opaque
// startup exit; with tun present and no instances, Start is a no-op.
func TestStartPreconditions(t *testing.T) {
	old := statTun
	t.Cleanup(func() { statTun = old })

	statTun = func() bool { return false }
	a := New(core.Options{WorkDir: t.TempDir(), BinPath: "/usr/sbin/openvpn"})
	if err := a.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "/dev/net/tun") {
		t.Fatalf("err=%v, want the explicit tun error", err)
	}

	statTun = func() bool { return true }
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("err=%v, want a clean no-op start with no instances", err)
	}

	noBin := New(core.Options{WorkDir: t.TempDir()})
	if err := noBin.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "no openvpn binary") {
		t.Fatalf("err=%v, want the missing-binary error", err)
	}
}

func TestRenderOpenVPN(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	out, err := a.Render(ovpnSpec())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Validate(out); err != nil {
		t.Fatal(err)
	}
	inst := filepath.Join(dir, "ovpn-ovpn-jp")
	conf, err := os.ReadFile(filepath.Join(inst, "server.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"port 1194", "proto udp", "server 10.11.0.0 255.255.255.0",
		"tls-crypt-v2 " + filepath.Join(inst, "tls-server.key"),
		"crl-verify " + filepath.Join(inst, "crl.pem"),
		"management " + filepath.Join(inst, "mgmt.sock") + " unix",
		"push \"redirect-gateway def1 bypass-dhcp\"",
		"push \"route 192.168.0.0 255.255.255.0\"",
		"push \"dhcp-option DNS 1.1.1.1\"",
		"max-clients 50", "dh none", "mssfix 1400",
	} {
		if !strings.Contains(string(conf), want) {
			t.Fatalf("conf missing %q:\n%s", want, conf)
		}
	}
	for _, f := range []string{"ca.crt", "server.crt", "server.key", "crl.pem", "tls-server.key"} {
		if _, err := os.Stat(filepath.Join(inst, f)); err != nil {
			t.Fatal(f, err)
		}
	}
	st := a.Health(context.Background())
	if st.Inbounds != 1 || st.Running {
		t.Fatalf("health = %+v", st)
	}
}

// The push options are strictly opt-in: with no DNS and the
// redirect-gateway switch off, the rendered config must not push
// anything (the baseline TestRenderOpenVPN covers the on state).
func TestRenderOpenVPNNoPushOptions(t *testing.T) {
	a := New(core.Options{WorkDir: t.TempDir()})
	spec := ovpnSpec()
	spec.Inbounds[0].Protocol.VPNDNS = nil
	spec.Inbounds[0].Protocol.OVPNRedirectGW = false
	spec.Inbounds[0].Protocol.OVPNRoutes = nil
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(a.opt.WorkDir, "ovpn-ovpn-jp", "server.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"dhcp-option", "redirect-gateway", "push \""} {
		if strings.Contains(string(conf), unwanted) {
			t.Fatalf("conf must not contain %q without push options:\n%s", unwanted, conf)
		}
	}
}

func TestRenderOpenVPNFailClosed(t *testing.T) {
	a := New(core.Options{WorkDir: t.TempDir()})
	spec := ovpnSpec()
	spec.Inbounds[0].Security.CRLPEM = ""
	if _, err := a.Render(spec); err == nil {
		t.Fatal("missing CRL must fail")
	}
	spec = ovpnSpec()
	spec.Inbounds[0].Protocol.OVPNMode = "certpass"
	spec.Inbounds[0].Users = []model.User{{ID: "u1", VPNUsername: "alice", VPNPassword: "pw-1"}}
	if _, err := a.Render(spec); err != nil {
		t.Fatalf("certpass render: %v", err)
	}
	dir2 := filepath.Join(a.opt.WorkDir, "ovpn-ovpn-jp")
	users, err := os.ReadFile(filepath.Join(dir2, "users.txt"))
	if err != nil || string(users) != "alice\tpw-1\n" {
		t.Fatalf("users.txt = %q, %v", users, err)
	}
	conf, _ := os.ReadFile(filepath.Join(dir2, "server.conf"))
	if !strings.Contains(string(conf), "auth-user-pass-verify") || !strings.Contains(string(conf), "script-security 2") {
		t.Fatalf("certpass conf missing auth lines:\n%s", conf)
	}
	spec = ovpnSpec()
	spec.Inbounds[0].Transport = model.TransportSpec{Type: "ws"}
	if _, err := a.Render(spec); err == nil {
		t.Fatal("unsupported transport must fail")
	}
}

func TestRenderOpenVPNTCPAndStaticIP(t *testing.T) {
	a := New(core.Options{WorkDir: t.TempDir()})
	spec := ovpnSpec()
	spec.Inbounds[0].Transport = model.TransportSpec{Type: model.TransTCP}
	spec.Inbounds[0].Users = []model.User{
		{ID: "u1", VPNUsername: "alice", VPNStaticIP: "10.11.0.2"},
		{ID: "u2", VPNUsername: "bob"},
	}
	if _, err := a.Render(spec); err != nil {
		t.Fatalf("tcp render: %v", err)
	}
	dir := filepath.Join(a.opt.WorkDir, "ovpn-ovpn-jp")
	conf, _ := os.ReadFile(filepath.Join(dir, "server.conf"))
	if !strings.Contains(string(conf), "proto tcp-server") || strings.Contains(string(conf), "explicit-exit-notify") {
		t.Fatalf("tcp conf wrong:\n%s", conf)
	}
	if strings.Contains(string(conf), "mssfix") {
		t.Fatalf("mssfix is UDP-only and must not render for TCP:\n%s", conf)
	}
	if !strings.Contains(string(conf), "client-config-dir") {
		t.Fatalf("static conf missing ccd:\n%s", conf)
	}
	ccd, err := os.ReadFile(filepath.Join(dir, "ccd", "alice"))
	if err != nil || string(ccd) != "ifconfig-push 10.11.0.2 255.255.255.0\n" {
		t.Fatalf("ccd alice = %q, %v", ccd, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ccd", "bob")); !os.IsNotExist(err) {
		t.Fatal("user without a static address must not get a ccd entry")
	}
}
