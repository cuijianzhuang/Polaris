package panel

import (
	"net"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// The protocol-completion templates (ShadowTLS / Naive / SOCKS / HTTP
// and the four remote-access VPN protocols) must stay in the builtin
// seed with the agreed parameters: disjoint VPN pools that also avoid
// the 10.8.0.0/24 WireGuard range, fixed service ports, and the drawer
// presets' DNS.
func TestBuiltinTemplatesCoverNewProtocols(t *testing.T) {
	byProto := map[model.Protocol]store.TemplateItem{}
	for _, tpl := range builtinTemplates() {
		for _, it := range tpl.Items.V {
			byProto[it.Protocol.Type] = it
		}
	}
	dns := []string{"1.1.1.1", "8.8.8.8"}
	check := func(p model.Protocol, want store.TemplateItem) {
		t.Helper()
		got, ok := byProto[p]
		if !ok {
			t.Fatalf("no builtin template item for protocol %s", p)
		}
		if got.Core != want.Core || got.Protocol.VPNPoolV4 != want.Protocol.VPNPoolV4 ||
			(want.Port.Mode != "" && got.Port != want.Port) || got.Protocol.OVPNMode != want.Protocol.OVPNMode {
			t.Fatalf("%s: got core=%s pool=%q port=%+v mode=%q, want core=%s pool=%q port=%+v mode=%q",
				p, got.Core, got.Protocol.VPNPoolV4, got.Port, got.Protocol.OVPNMode,
				want.Core, want.Protocol.VPNPoolV4, want.Port, want.Protocol.OVPNMode)
		}
	}
	fixed := func(port int) store.PortPolicy { return store.PortPolicy{Mode: "fixed", Fixed: port} }
	check(model.ProtoShadowTLS, store.TemplateItem{Core: model.CoreSingbox})
	check(model.ProtoNaive, store.TemplateItem{Core: model.CoreSingbox})
	check(model.ProtoSOCKS, store.TemplateItem{Core: model.CoreAuto})
	check(model.ProtoHTTP, store.TemplateItem{Core: model.CoreAuto})
	check(model.ProtoIKEv2, store.TemplateItem{Core: model.CoreStrongswan, Port: fixed(500),
		Protocol: model.ProtocolSpec{VPNPoolV4: "10.9.0.0/24"}})
	check(model.ProtoL2TP, store.TemplateItem{Core: model.CoreStrongswan, Port: fixed(500),
		Protocol: model.ProtocolSpec{VPNPoolV4: "10.10.0.0/24"}})
	check(model.ProtoIPSec, store.TemplateItem{Core: model.CoreStrongswan, Port: fixed(500),
		Protocol: model.ProtocolSpec{VPNPoolV4: "10.11.0.0/24"}})
	check(model.ProtoOpenVPN, store.TemplateItem{Core: model.CoreOpenVPN, Port: fixed(1194),
		Protocol: model.ProtocolSpec{VPNPoolV4: "10.12.0.0/24", OVPNMode: "certpass"}})

	if got := byProto[model.ProtoShadowTLS]; got.Protocol.HandshakeServer != "www.microsoft.com:443" {
		t.Fatalf("shadowtls handshake = %q", got.Protocol.HandshakeServer)
	}
	if got := byProto[model.ProtoSOCKS]; !got.Protocol.UDP {
		t.Fatal("socks template must allow UDP")
	}
	if got := byProto[model.ProtoIPSec]; got.Protocol.VPNGroup != "" {
		t.Fatal("xauth template must leave the group empty (main mode)")
	}
	if got := byProto[model.ProtoOpenVPN]; got.Protocol.OVPNStaticIP {
		t.Fatal("openvpn template must keep static IPs off")
	}
	if got := byProto[model.ProtoIKEv2]; got.Protocol.VPNSelfSigned {
		t.Fatal("ikev2 template must default to a domain certificate, not self-signed")
	}

	// VPN pools: pairwise disjoint and clear of the WireGuard range.
	_, wg, _ := net.ParseCIDR("10.8.0.0/24")
	var pools []*net.IPNet
	for _, p := range []model.Protocol{model.ProtoIKEv2, model.ProtoL2TP, model.ProtoIPSec, model.ProtoOpenVPN} {
		_, n, err := net.ParseCIDR(byProto[p].Protocol.VPNPoolV4)
		if err != nil {
			t.Fatalf("%s pool: %v", p, err)
		}
		pools = append(pools, n)
		for _, d := range byProto[p].Protocol.VPNDNS {
			_ = d
		}
		if len(byProto[p].Protocol.VPNDNS) != len(dns) || byProto[p].Protocol.VPNDNS[0] != dns[0] || byProto[p].Protocol.VPNDNS[1] != dns[1] {
			t.Fatalf("%s dns = %v, want %v", p, byProto[p].Protocol.VPNDNS, dns)
		}
	}
	overlap := func(a, b *net.IPNet) bool { return a.Contains(b.IP) || b.Contains(a.IP) }
	for i, a := range pools {
		if overlap(a, wg) {
			t.Fatalf("pool %s overlaps the WireGuard range", a)
		}
		for _, b := range pools[i+1:] {
			if overlap(a, b) {
				t.Fatalf("pools %s and %s overlap", a, b)
			}
		}
	}
}

func vpnTemplateNodes(t *testing.T, s *Server) {
	t.Helper()
	nodes := []store.Node{
		{ID: "vpnsw", Name: "vpnsw", Address: "203.0.113.10", Domain: "vpn.example.com", DefaultCore: model.CoreStrongswan},
		{ID: "vpnopen", Name: "vpnopen", Address: "203.0.113.11", Domain: "ovpn.example.com", DefaultCore: model.CoreOpenVPN},
	}
	cores := []store.Core{
		{ID: "csw", NodeID: "vpnsw", Type: model.CoreStrongswan, Version: "5.9.14"},
		{ID: "covpn", NodeID: "vpnopen", Type: model.CoreOpenVPN, Version: "2.6.12"},
	}
	for _, n := range nodes {
		if err := s.st.DB.Create(&n).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, cr := range cores {
		if err := s.st.DB.Create(&cr).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// Every VPN builtin template must plan cleanly on a node carrying its
// core: the generation path (prepareInbound + assignCore + port
// policy) yields a valid inbound on the fixed service port.
func TestBuiltinVPNTemplatesPlan(t *testing.T) {
	s := newTestServer(t)
	vpnTemplateNodes(t, s)
	byName := map[string]store.InboundTemplate{}
	for _, tpl := range builtinTemplates() {
		byName[tpl.Name] = tpl
	}
	for _, tc := range []struct {
		tpl, nodeID string
		core        model.CoreType
		port        int
		pool        string
	}{
		{"IKEv2 远程接入", "vpnsw", model.CoreStrongswan, 500, "10.9.0.0/24"},
		{"L2TP/IPsec 远程接入", "vpnsw", model.CoreStrongswan, 500, "10.10.0.0/24"},
		{"IPsec (XAUTH) 远程接入", "vpnsw", model.CoreStrongswan, 500, "10.11.0.0/24"},
		{"OpenVPN 远程接入", "vpnopen", model.CoreOpenVPN, 1194, "10.12.0.0/24"},
	} {
		tpl, ok := byName[tc.tpl]
		if !ok {
			t.Fatalf("builtin template %q missing", tc.tpl)
		}
		var node store.Node
		if err := s.st.DB.First(&node, "id = ?", tc.nodeID).Error; err != nil {
			t.Fatal(err)
		}
		np := s.planNode(&tpl, &node, &planOptions{}, false)
		if np.Error != "" || len(np.Items) != 1 {
			t.Fatalf("%s: plan = %+v", tc.tpl, np)
		}
		pi := np.Items[0]
		if pi.Result != "new" || pi.inbound == nil {
			t.Fatalf("%s: result %q (%s)", tc.tpl, pi.Result, pi.Reason)
		}
		m := pi.inbound
		if m.Core != tc.core || m.Port != tc.port || m.Protocol.VPNPoolV4 != tc.pool {
			t.Fatalf("%s: core=%s port=%d pool=%q", tc.tpl, m.Core, m.Port, m.Protocol.VPNPoolV4)
		}
		if err := m.Validate(); err != nil {
			t.Fatalf("%s: planned inbound invalid: %v", tc.tpl, err)
		}
		if m.Protocol.Type == model.ProtoOpenVPN && m.Protocol.OVPNTLSServerKey == "" {
			t.Fatal("openvpn plan did not generate the tls-crypt server key")
		}
	}
}

// End to end through the wizard API: preview + apply of the OpenVPN
// and IKEv2 builtin templates materialises the inbounds.
func TestBuiltinVPNTemplatesApply(t *testing.T) {
	s, _, c := newAdminClient(t)
	vpnTemplateNodes(t, s)
	for _, tc := range []struct{ tpl, nodeID string }{
		{"OpenVPN 远程接入", "vpnopen"},
		{"IKEv2 远程接入", "vpnsw"},
	} {
		var tpl store.InboundTemplate
		if err := s.st.DB.Where("name = ?", tc.tpl).First(&tpl).Error; err != nil {
			t.Fatalf("%s not seeded: %v", tc.tpl, err)
		}
		opt := map[string]any{"nodeIds": []string{tc.nodeID}, "autoPort": true, "reassign": true}
		preview := previewFixture(t, c, tpl.ID, opt)
		opt["planId"] = preview["planId"]
		code, out := c.do("POST", "/templates/"+tpl.ID+"/apply", opt)
		if code != 200 || out["state"] != "finished" {
			t.Fatalf("%s apply: %d %v", tc.tpl, code, out)
		}
		var rows []store.Inbound
		if err := s.st.DB.Where("template_id = ?", tpl.ID).Find(&rows).Error; err != nil || len(rows) != 1 {
			t.Fatalf("%s: inbounds = %d, err %v", tc.tpl, len(rows), err)
		}
		m := s.toModelInbound(&rows[0])
		if err := m.Validate(); err != nil {
			t.Fatalf("%s: applied inbound invalid: %v", tc.tpl, err)
		}
	}
}
