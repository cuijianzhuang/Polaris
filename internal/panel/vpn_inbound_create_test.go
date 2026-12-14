package panel

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Creating a VPN inbound through the admin API must work end to end:
// the model validation gate once rejected every VPN protocol with
// `unknown protocol "ikev2"` because the VPN protocols are kept out
// of the subscription-facing AllProtocols list.
func TestCreateVPNInboundThroughAPI(t *testing.T) {
	s, _, admin := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "nvpn", Name: "Tokyo", Address: "203.0.113.9", DefaultCore: model.CoreStrongswan})
	db.Create(&store.Core{ID: "cvpn", NodeID: "nvpn", Type: model.CoreStrongswan, Version: "system"})
	body := map[string]any{"nodeId": "nvpn", "core": "strongswan", "tag": "ikev2-main", "port": 500,
		"protocol":  map[string]any{"type": "ikev2", "vpnPoolV4": "10.9.0.0/24", "vpnDns": []string{"1.1.1.1", "8.8.8.8"}},
		"transport": map[string]any{"type": "udp"}, "security": map[string]any{"type": "tls"}}
	if code, out := admin.do("POST", "/inbounds", body); code != 201 {
		t.Fatalf("create ikev2 inbound: %d %v", code, out)
	}
}
