package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// TestNodeLineLabel pins the node line label: it round-trips through
// the node API and follows the node name into subscription output.
func TestNodeLineLabel(t *testing.T) {
	s, srv, c := newAdminClient(t)
	for _, v := range []any{
		&store.Node{ID: "ln", Name: "Tokyo", Address: "203.0.113.10", Flag: "JP", Region: "Tokyo"},
		&store.Inbound{ID: "lv", NodeID: "ln", Tag: "vless", Port: 443, Core: model.CoreXray, Enabled: true,
			Protocol:  store.NewJSON(model.ProtocolSpec{Type: model.ProtoVLESS}),
			Transport: store.NewJSON(model.TransportSpec{Type: model.TransWS, Path: "/ws"}),
			Security:  store.NewJSON(model.SecuritySpec{Type: model.SecTLS})},
		&store.Group{ID: "lg", Name: "line-group"},
		&store.GroupInbound{GroupID: "lg", InboundID: "lv"},
		&store.User{ID: "lu", Username: "lineuser", Status: "active",
			UUID: "11111111-2222-3333-4444-555555555555", Password: "pw",
			SubToken: "line-sub-token-0123456789abcdef"},
		&store.UserGroup{UserID: "lu", GroupID: "lg"},
	} {
		if err := s.st.DB.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	if code, out := c.do("PUT", "/nodes/ln", map[string]any{"name": "Tokyo", "address": "203.0.113.10", "line": "IEPL"}); code != 200 {
		t.Fatalf("set line: %d %v", code, out)
	}
	var n store.Node
	s.st.DB.First(&n, "id = ?", "ln")
	if n.Line != "IEPL" {
		t.Fatalf("stored line %q", n.Line)
	}
	if _, body := getSub(t, srv.URL, "line-sub-token-0123456789abcdef"); !strings.Contains(body, "Tokyo") || !strings.Contains(body, "IEPL") {
		t.Fatalf("subscription names should carry the line label:\n%s", body)
	}
	// An over-long label is rejected, and clearing the label removes it
	// from the rendered names again.
	if code, _ := c.do("PUT", "/nodes/ln", map[string]any{"name": "Tokyo", "address": "203.0.113.10", "line": strings.Repeat("线", 33)}); code != 400 {
		t.Fatalf("long line: %d", code)
	}
	if code, out := c.do("PUT", "/nodes/ln", map[string]any{"name": "Tokyo", "address": "203.0.113.10", "line": ""}); code != 200 {
		t.Fatalf("clear line: %d %v", code, out)
	}
	if _, body := getSub(t, srv.URL, "line-sub-token-0123456789abcdef"); strings.Contains(body, "IEPL") {
		t.Fatalf("cleared line still rendered:\n%s", body)
	}
}
