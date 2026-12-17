package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Traffic-policy batch 2: panel-side save validation for the DMZ
// user and directional group rules, and the spec-build resolution
// of the DMZ address + user group names.

func TestOVPNPolicySaveValidation(t *testing.T) {
	s, _, _ := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Group{ID: "g1", Name: "staff"})
	db.Create(&store.User{ID: "u1", Username: "alice", VPNUsername: "alice-vpn"})

	mk := func(p model.ProtocolSpec) *model.Inbound {
		p.Type = model.ProtoOpenVPN
		p.VPNPoolV4 = "10.11.0.0/24"
		return &model.Inbound{Tag: "ovpn-pol", Port: 1194, Core: model.CoreOpenVPN, Protocol: p}
	}
	// DMZ naming a nonexistent VPN username is refused at save.
	if err := s.prepareInbound(mk(model.ProtocolSpec{OVPNStaticIP: true, OVPNDMZUser: "ghost"})); err == nil ||
		!strings.Contains(err.Error(), "DMZ") {
		t.Fatalf("unknown DMZ user must be refused, got %v", err)
	}
	// DMZ without static IP is refused (model validation via
	// prepareInbound's tail).
	if err := s.prepareInbound(mk(model.ProtocolSpec{OVPNDMZUser: "alice-vpn"})); err == nil {
		t.Fatal("DMZ without static IP must be refused")
	}
	// DMZ naming the real user with static IP on passes, and a
	// payload-carried resolved address is stripped.
	m := mk(model.ProtocolSpec{OVPNStaticIP: true, OVPNDMZUser: "alice-vpn", OVPNDMZIP: "10.11.0.99"})
	if err := s.prepareInbound(m); err != nil {
		t.Fatalf("valid DMZ must pass: %v", err)
	}
	if m.Protocol.OVPNDMZIP != "" {
		t.Fatal("payload-carried OVPNDMZIP must be stripped at save")
	}
	// Group rules must reference existing groups, by name.
	if err := s.prepareInbound(mk(model.ProtocolSpec{
		OVPNGroupRules: []model.OVPNGroupRule{{From: "staff", To: "ghosts"}},
	})); err == nil || !strings.Contains(err.Error(), "ghosts") {
		t.Fatalf("rule naming an unknown group must be refused, got %v", err)
	}
	db.Create(&store.Group{ID: "g2", Name: "guests"})
	if err := s.prepareInbound(mk(model.ProtocolSpec{
		OVPNGroupRules: []model.OVPNGroupRule{{From: "staff", To: "guests"}},
	})); err != nil {
		t.Fatalf("rule between existing groups must pass: %v", err)
	}
}
