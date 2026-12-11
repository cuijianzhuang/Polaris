package panel

import (
	"net/http"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// TestPrepareInboundGeneratesECH: an ECH TLS inbound saved without
// key material gets a generated pair under its server name.
func TestPrepareInboundGeneratesECH(t *testing.T) {
	s := newTestServer(t)
	m := &model.Inbound{Tag: "ech", Port: 24445,
		Protocol: model.ProtocolSpec{Type: model.ProtoVLESS},
		Security: model.SecuritySpec{Type: model.SecTLS, ServerName: "example.com", ECH: true}}
	if err := s.prepareInbound(m); err != nil {
		t.Fatal(err)
	}
	if m.Security.ECHConfigList == "" || m.Security.ECHServerKeys == "" {
		t.Fatal("ECH pair not generated")
	}
	// Idempotent: a second pass keeps the pair.
	cl, sk := m.Security.ECHConfigList, m.Security.ECHServerKeys
	if err := s.prepareInbound(m); err != nil {
		t.Fatal(err)
	}
	if m.Security.ECHConfigList != cl || m.Security.ECHServerKeys != sk {
		t.Fatal("ECH pair regenerated on second pass")
	}
	// No server name → clear error, no keys.
	m2 := &model.Inbound{Tag: "ech2", Port: 24446,
		Protocol: model.ProtocolSpec{Type: model.ProtoVLESS},
		Security: model.SecuritySpec{Type: model.SecTLS, ECH: true}}
	if err := s.prepareInbound(m2); err == nil {
		t.Fatal("ECH without a server name must fail")
	}
}

// TestToolsECH: the generation endpoint returns a usable pair.
func TestToolsECH(t *testing.T) {
	_, _, c := newAdminClient(t)
	code, out := c.do(http.MethodPost, "/tools/ech", map[string]any{"publicName": "example.com"})
	if code != http.StatusOK {
		t.Fatalf("status %d: %v", code, out)
	}
	if out["configList"] == "" || out["configList"] == nil || out["serverKeys"] == "" || out["serverKeys"] == nil {
		t.Fatalf("empty pair: %+v", out)
	}
}
