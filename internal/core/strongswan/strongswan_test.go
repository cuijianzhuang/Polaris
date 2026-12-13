package strongswan

import (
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
