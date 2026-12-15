package panel

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// VPN dispatch visibility: the spec builder fails closed on VPN
// inbounds, and every refusal must be recorded as a block code —
// at build time (buildSpec's map), on the inbound row (Publish),
// and in the node view the UI renders — instead of dropping the
// inbound silently.

func dispatchBlocks(t *testing.T, s *Server) map[string]string {
	t.Helper()
	_, blocks, err := s.buildSpec("n1")
	if err != nil {
		t.Fatal(err)
	}
	if blocks == nil {
		t.Fatal("blocks map must be evaluated for an admin node")
	}
	return blocks
}

func storedBlock(t *testing.T, s *Server, inboundID string) string {
	t.Helper()
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", inboundID).Error; err != nil {
		t.Fatal(err)
	}
	return row.DispatchBlock
}

func TestVPNDispatchBlockOpenVPNFeature(t *testing.T) {
	s, _, _ := ovpnFixture(t, nil)
	if in := specInbound(t, s, "o1"); in != nil {
		t.Fatal("openvpn inbound dispatched without vpn-openvpn-v1")
	}
	if got := dispatchBlocks(t, s)["o1"]; got != "feature:"+model.VPNOpenVPNFeature {
		t.Fatalf("block = %q, want feature:%s", got, model.VPNOpenVPNFeature)
	}
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatal(err)
	}
	if got := storedBlock(t, s, "o1"); got != "feature:"+model.VPNOpenVPNFeature {
		t.Fatalf("stored block = %q, want feature:%s", got, model.VPNOpenVPNFeature)
	}
	// The node view the node page renders carries the note.
	var found *dispatchBlockNote
	for _, v := range s.nodeViews() {
		if v.ID == "n1" {
			for i := range v.DispatchBlocks {
				if v.DispatchBlocks[i].InboundID == "o1" {
					found = &v.DispatchBlocks[i]
				}
			}
		}
	}
	if found == nil || found.Tag != "ovpn-jp" || found.Core != model.CoreOpenVPN {
		t.Fatalf("node view dispatch blocks = %+v", found)
	}
}

func TestVPNDispatchBlockIKEv2Cert(t *testing.T) {
	s, _, _ := vpnFixture(t, []string{model.VPNIKEv2Feature}, false)
	if in := specInbound(t, s, "v1"); in != nil {
		t.Fatal("IKEv2 inbound without a certificate was dispatched")
	}
	if got := dispatchBlocks(t, s)["v1"]; got != "cert" {
		t.Fatalf("block = %q, want cert", got)
	}
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatal(err)
	}
	if got := storedBlock(t, s, "v1"); got != "cert" {
		t.Fatalf("stored block = %q, want cert", got)
	}
}

func TestVPNDispatchBlockL2TPPSK(t *testing.T) {
	s, _, _ := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", AgentFeatures: store.NewJSON([]string{model.VPNL2TPFeature})})
	db.Create(&store.Inbound{
		ID: "l1", NodeID: "n1", Tag: "l2tp-jp", Core: model.CoreStrongswan, Port: 1701, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoL2TP, VPNPoolV4: "10.10.0.0/24"}),
	})
	if in := specInbound(t, s, "l1"); in != nil {
		t.Fatal("L2TP inbound without a PSK was dispatched")
	}
	if got := dispatchBlocks(t, s)["l1"]; got != "psk" {
		t.Fatalf("block = %q, want psk", got)
	}
}

func TestVPNDispatchBlockXAUTHFeature(t *testing.T) {
	s, _, _ := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", AgentFeatures: store.NewJSON([]string{})})
	db.Create(&store.Inbound{
		ID: "x1", NodeID: "n1", Tag: "ipsec-jp", Core: model.CoreStrongswan, Port: 500, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoIPSec, VPNPSK: s.st.Box.Seal("groupsecret"), VPNPoolV4: "10.11.0.0/24"}),
	})
	if in := specInbound(t, s, "x1"); in != nil {
		t.Fatal("XAUTH inbound dispatched without vpn-ikev2-v1")
	}
	if got := dispatchBlocks(t, s)["x1"]; got != "feature:"+model.VPNIKEv2Feature {
		t.Fatalf("block = %q, want feature:%s", got, model.VPNIKEv2Feature)
	}
}

func TestVPNDispatchBlockOpenVPNTLSKey(t *testing.T) {
	s, _, _ := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com", AgentFeatures: store.NewJSON([]string{model.VPNOpenVPNFeature})})
	// A row whose tls-crypt server key was never generated (the API
	// generates one on save; this is the legacy/broken state the
	// gate exists for).
	db.Create(&store.Inbound{
		ID: "o1", NodeID: "n1", Tag: "ovpn-jp", Core: model.CoreOpenVPN, Port: 1194, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoOpenVPN, VPNPoolV4: "10.12.0.0/24"}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	if in := specInbound(t, s, "o1"); in != nil {
		t.Fatal("openvpn inbound without a tls-crypt server key was dispatched")
	}
	if got := dispatchBlocks(t, s)["o1"]; got != "tlskey" {
		t.Fatalf("block = %q, want tlskey", got)
	}
}

func TestVPNDispatchBlockClearsWhenGateOpens(t *testing.T) {
	s, _, _ := ovpnFixture(t, nil)
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatal(err)
	}
	if got := storedBlock(t, s, "o1"); got == "" {
		t.Fatal("block must be recorded while the gate is closed")
	}
	// The node agent comes back advertising the capability.
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", "n1").Error; err != nil {
		t.Fatal(err)
	}
	node.AgentFeatures = store.NewJSON([]string{model.VPNOpenVPNFeature})
	if err := s.st.DB.Save(&node).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatal(err)
	}
	if in := specInbound(t, s, "o1"); in == nil {
		t.Fatal("openvpn inbound must be dispatched once the gate opens")
	}
	if got := storedBlock(t, s, "o1"); got != "" {
		t.Fatalf("stored block = %q, want cleared", got)
	}
}
