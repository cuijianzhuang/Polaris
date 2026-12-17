package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Batch-2 render knobs, panel side: DCO dispatch is fail-closed
// (an inbound with the knob on is held back, with the block code
// recorded, until the node advertises vpn-openvpn-dco-v1), and the
// mirrored knobs (reneg-sec / tun-mtu) land in the assembled client
// profile while unset knobs keep it byte-identical.

func TestOVPNDCODispatchFailClosed(t *testing.T) {
	s, _, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	setOVPNMultiRemote(t, s, func(p *model.ProtocolSpec) { p.OVPNDCO = true })

	if in := specInbound(t, s, "o1"); in != nil {
		t.Fatal("DCO inbound dispatched to a node without vpn-openvpn-dco-v1")
	}
	if got := dispatchBlocks(t, s)["o1"]; got != "feature:"+model.VPNOpenVPNDCOFeature {
		t.Fatalf("block = %q, want feature:%s", got, model.VPNOpenVPNDCOFeature)
	}
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatal(err)
	}
	if got := storedBlock(t, s, "o1"); got != "feature:"+model.VPNOpenVPNDCOFeature {
		t.Fatalf("stored block = %q, want feature:%s", got, model.VPNOpenVPNDCOFeature)
	}

	// Node advertises DCO: the inbound dispatches and the block
	// clears.
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", "n1").Error; err != nil {
		t.Fatal(err)
	}
	node.AgentFeatures = store.NewJSON([]string{model.VPNOpenVPNFeature, model.VPNOpenVPNDCOFeature})
	if err := s.st.DB.Save(&node).Error; err != nil {
		t.Fatal(err)
	}
	if in := specInbound(t, s, "o1"); in == nil {
		t.Fatal("DCO inbound not dispatched to a DCO-capable node")
	} else if !in.Protocol.OVPNDCO {
		t.Fatal("dispatched inbound lost the DCO knob")
	}
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatal(err)
	}
	if got := storedBlock(t, s, "o1"); got != "" {
		t.Fatalf("stored block = %q, want cleared", got)
	}
}

func TestOVPNProfileKnobs(t *testing.T) {
	// The batch-3 fixture carries a real tls-crypt-v2 server key,
	// which profile assembly requires (ovpnFixture's stub key
	// cannot wrap client keys).
	s, _, alice, _ := ovpnBatch3Fixture(t)
	base := assembleFixtureProfile(t, s, alice)
	for _, unwanted := range []string{"reneg-sec", "tun-mtu"} {
		if strings.Contains(base, unwanted) {
			t.Fatalf("default profile must not contain %q:\n%s", unwanted, base)
		}
	}

	setOVPNMultiRemote(t, s, func(p *model.ProtocolSpec) {
		p.OVPNRenegSec = 1800
		p.OVPNTunMTU = 1400
	})
	got := assembleFixtureProfile(t, s, alice)
	for _, want := range []string{"reneg-sec 1800\n", "tun-mtu 1400\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("profile missing %q:\n%s", want, got)
		}
	}
	// Everything before the knob lines is unchanged: the profile is
	// the baseline plus exactly the two knob lines (they render
	// right after the verb line, before auth-user-pass / key blocks
	// — here: before the <ca> block).
	want := strings.Replace(base, "<ca>", "reneg-sec 1800\ntun-mtu 1400\n<ca>", 1)
	if got != want {
		t.Fatalf("profile = baseline + knob lines expected:\n%s\nwant:\n%s", got, want)
	}
}
