package strongswan

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

func testOpts(t *testing.T) core.Options {
	t.Helper()
	return core.Options{Version: "5.9", WorkDir: t.TempDir()}
}

func ikeSpec() *model.NodeSpec {
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i1", Tag: "ikev2-jp", Core: model.CoreStrongswan, Enabled: true,
			Protocol: model.ProtocolSpec{Type: model.ProtoIKEv2, VPNPoolV4: "10.9.0.0/24", VPNDNS: []string{"1.1.1.1", "8.8.8.8"}},
			Security: model.SecuritySpec{Type: model.SecTLS, ServerName: "jp.example.com", CertPEM: "CERT", KeyPEM: "KEY"},
			Users: []model.User{
				{ID: "u1", VPNUsername: "alice", VPNPassword: "s3cret"},
				{ID: "u2", VPNUsername: "bob", VPNPassword: "hunter2"},
				{ID: "u3"}, // no VPN credentials: must be skipped
			},
		}},
	}
}

func TestRenderIKEv2(t *testing.T) {
	a := New(testOpts(t))
	cfg, err := a.Render(ikeSpec())
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, want := range []string{
		"ikev2-jp", "version = 2", "auth = pubkey", "auth = eap-mschapv2",
		"addrs = 10.9.0.0/24", "dns = 1.1.1.1,8.8.8.8",
		`id = "alice"`, `secret = "s3cret"`, `id = "bob"`,
		// Windows built-in client compatibility (design §7).
		"aes128-sha1-modp1024", "aes256-sha256-modp2048",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("config missing %q\n%s", want, s)
		}
	}
	if strings.Contains(s, "u3") {
		t.Errorf("user without VPN credentials leaked into config\n%s", s)
	}
	if err := a.Validate(cfg); err != nil {
		t.Errorf("rendered config does not validate: %v", err)
	}
}

func TestRenderIKEv2RequiresCertificate(t *testing.T) {
	spec := ikeSpec()
	spec.Inbounds[0].Security.CertPEM = ""
	a := New(testOpts(t))
	if _, err := a.Render(spec); err == nil {
		t.Fatal("IKEv2 without a certificate must fail closed (design D4)")
	}
}

func TestRenderRejectsBadPoolAndL2TP(t *testing.T) {
	spec := ikeSpec()
	spec.Inbounds[0].Protocol.VPNPoolV4 = "not-a-cidr"
	a := New(testOpts(t))
	if _, err := a.Render(spec); err == nil {
		t.Fatal("bad pool CIDR must be rejected")
	}
	spec = ikeSpec()
	spec.Inbounds[0].Protocol.Type = model.ProtoL2TP
	if _, err := a.Render(spec); err == nil {
		t.Fatal("L2TP is batch 3 and must be rejected for now")
	}
}

func TestCapabilities(t *testing.T) {
	a := New(testOpts(t))
	cs := a.Capabilities("5.9")
	if !cs.Supports(model.ProtoIKEv2, model.TransUDP, model.SecTLS) {
		t.Fatal("IKEv2 combo missing from capabilities")
	}
	if cs.Supports(model.ProtoL2TP, model.TransUDP, model.SecTLS) {
		t.Fatal("L2TP must not be advertised before batch 3")
	}
}

func TestRenderStagesCertsUnderSwanctlDirs(t *testing.T) {
	o := testOpts(t)
	a := New(o)
	if _, err := a.Render(ikeSpec()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"swanctl/x509/ikev2-jp.pem", "swanctl/private/ikev2-jp-key.pem"} {
		b, err := os.ReadFile(filepath.Join(o.WorkDir, p))
		if err != nil || len(b) == 0 {
			t.Fatalf("%s: err=%v", p, err)
		}
	}
	if len(a.pools) != 1 || a.pools[0] != "10.9.0.0/24" {
		t.Fatalf("pools=%v", a.pools)
	}
}

func TestPoolNATRules(t *testing.T) {
	rules := poolNATRules([]string{"10.9.0.0/24", "fd00:9::/64"})
	if len(rules) != 6 {
		t.Fatalf("rules=%d, want 6", len(rules))
	}
	if got := rules[0].withVerb("-A"); strings.Join(got, " ") != "-t nat -A POSTROUTING -s 10.9.0.0/24 -j MASQUERADE" {
		t.Fatalf("nat rule: %v", got)
	}
	if got := rules[1].withVerb("-D"); strings.Join(got, " ") != "-D FORWARD -s 10.9.0.0/24 -j ACCEPT" {
		t.Fatalf("fwd rule: %v", got)
	}
	if rules[3].bin != "ip6tables" {
		t.Fatalf("v6 rule bin=%s", rules[3].bin)
	}
}

func TestLoadAllCommand(t *testing.T) {
	oldRun, oldLook := runCmd, lookPath
	t.Cleanup(func() { runCmd, lookPath = oldRun, oldLook })
	lookPath = func(n string) (string, error) { return "/usr/sbin/" + n, nil }
	var got []string
	runCmd = func(ctx context.Context, name string, args ...string) (string, error) {
		got = append([]string{name}, args...)
		return "", nil
	}
	o := testOpts(t)
	a := New(o)
	if err := a.loadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "/usr/sbin/swanctl --load-all --file " + filepath.Join(o.WorkDir, "swanctl.conf") + " --directory " + filepath.Join(o.WorkDir, "swanctl")
	if strings.Join(got, " ") != want {
		t.Fatalf("cmd=%v\nwant %s", got, want)
	}
}

func l2tpSpec() *model.NodeSpec {
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i2", Tag: "l2tp-jp", Core: model.CoreStrongswan, Enabled: true, Port: 1701,
			Protocol: model.ProtocolSpec{Type: model.ProtoL2TP, VPNPSK: "sharedsecret", VPNPoolV4: "10.10.0.0/24", VPNDNS: []string{"1.1.1.1"}},
			Users: []model.User{
				{ID: "u1", VPNUsername: "alice", VPNPassword: "s3cret"},
				{ID: "u3"}, // no credentials: skipped everywhere
			},
		}},
	}
}

func TestRenderL2TP(t *testing.T) {
	oldChap := chapSecretsPath
	chapSecretsPath = filepath.Join(t.TempDir(), "chap-secrets")
	t.Cleanup(func() { chapSecretsPath = oldChap })
	o := testOpts(t)
	a := New(o)
	cfg, err := a.Render(l2tpSpec())
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, want := range []string{"version = 1", "mode = transport", "local_ts = dynamic[udp/1701]", "ike-l2tp-jp", `"sharedsecret"`, "eap-alice"} {
		if !strings.Contains(s, want) {
			t.Fatalf("config missing %q:\n%s", want, s)
		}
	}
	xl, err := os.ReadFile(filepath.Join(o.WorkDir, "xl2tpd.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(xl), "ip range = 10.10.0.2-10.10.0.254") || !strings.Contains(string(xl), "local ip = 10.10.0.1") {
		t.Fatalf("xl2tpd.conf:\n%s", xl)
	}
	chap, err := os.ReadFile(chapSecretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chap), "alice * s3cret *") {
		t.Fatalf("chap-secrets:\n%s", chap)
	}
	if !a.hasL2TP {
		t.Fatal("hasL2TP not set")
	}
}

func TestRenderL2TPRequiresPSK(t *testing.T) {
	a := New(testOpts(t))
	spec := l2tpSpec()
	spec.Inbounds[0].Protocol.VPNPSK = ""
	if _, err := a.Render(spec); err == nil {
		t.Fatal("L2TP without a PSK must fail closed")
	}
}

func TestPoolGatewayRange(t *testing.T) {
	gw, first, last, err := poolGatewayRange("192.168.9.0/29")
	if err != nil || gw != "192.168.9.1" || first != "192.168.9.2" || last != "192.168.9.6" {
		t.Fatalf("gw=%s first=%s last=%s err=%v", gw, first, last, err)
	}
	if _, _, _, err := poolGatewayRange("10.0.0.0/31"); err == nil {
		t.Fatal("a /31 pool must be rejected")
	}
}

func ipsecSpec(group string) *model.NodeSpec {
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i3", Tag: "ipsec-jp", Core: model.CoreStrongswan, Enabled: true, Port: 500,
			Protocol: model.ProtocolSpec{Type: model.ProtoIPSec, VPNPSK: "groupsecret", VPNGroup: group, VPNPoolV4: "10.11.0.0/24", VPNDNS: []string{"1.1.1.1", "8.8.8.8"}},
			Users:    []model.User{{ID: "u1", VPNUsername: "alice", VPNPassword: "s3cret"}},
		}},
	}
}

func TestRenderIPSecAggressive(t *testing.T) {
	a := New(testOpts(t))
	cfg, err := a.Render(ipsecSpec("roadwarriors"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, want := range []string{"version = 1", "aggressive = yes", "auth = xauth", "xauth-alice", "pools = ipsec-jp", "addrs = 10.11.0.0/24", "dns = 1.1.1.1,8.8.8.8", `"roadwarriors"`, `"groupsecret"`, "local_ts = 0.0.0.0/0"} {
		if !strings.Contains(s, want) {
			t.Fatalf("config missing %q:\n%s", want, s)
		}
	}
}

func TestRenderIPSecMainMode(t *testing.T) {
	a := New(testOpts(t))
	cfg, err := a.Render(ipsecSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "aggressive") {
		t.Fatalf("no group name must mean main mode:\n%s", cfg)
	}
}

func TestRenderIPSecRequiresPSK(t *testing.T) {
	a := New(testOpts(t))
	spec := ipsecSpec("")
	spec.Inbounds[0].Protocol.VPNPSK = ""
	if _, err := a.Render(spec); err == nil {
		t.Fatal("IPsec without a group PSK must fail closed")
	}
}
