package panel

import (
	"slices"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// VPN inbounds fail closed in the spec builder (design vpn-protocols
// D2/D4, openvpn-module): an inbound whose node does not advertise the
// per-protocol capability, or that lacks its key material, is dropped
// from the spec rather than rendered broken on the node. Dropping
// silently left admins with a core that never starts and no hint why,
// so the builder also records a machine-readable block code per
// inbound (store.Inbound.DispatchBlock) and the UI renders it as a
// localised reason next to the inbound and on the node's core card.
//
// The codes:
//
//	"feature:<flag>"  the node agent does not advertise <flag>
//	"cert"            IKEv2 inbound without certificate material
//	"psk"             L2TP / XAUTH inbound without a pre-shared key
//	"tlskey"          OpenVPN inbound without a tls-crypt server key
//	"wgkey"           WireGuard inbound without a server keypair
//	"protocol"        the inbound's protocol does not belong to its
//	                  VPN core (defensive; the API rejects these)
//
// vpnDispatchBlock evaluates the gates for one VPN-core inbound
// against the node's advertised features. m must already carry the
// resolved TLS material (BuildSpec fills Security.CertPEM from the
// bound certificate before calling). "" means dispatchable.
func vpnDispatchBlock(features []string, m *model.Inbound) string {
	switch m.Core {
	case model.CoreStrongswan:
		switch m.Protocol.Type {
		case model.ProtoIKEv2:
			if !slices.Contains(features, model.VPNIKEv2Feature) {
				return "feature:" + model.VPNIKEv2Feature
			}
			if m.Security.CertPEM == "" {
				return "cert"
			}
		case model.ProtoL2TP:
			if !slices.Contains(features, model.VPNL2TPFeature) {
				return "feature:" + model.VPNL2TPFeature
			}
			if m.Protocol.VPNPSK == "" {
				return "psk"
			}
		case model.ProtoIPSec:
			// XAUTH rides the same charon + swanctl binaries as
			// IKEv2, so it gates on the same capability.
			if !slices.Contains(features, model.VPNIKEv2Feature) {
				return "feature:" + model.VPNIKEv2Feature
			}
			if m.Protocol.VPNPSK == "" {
				return "psk"
			}
		default:
			return "protocol"
		}
	case model.CoreOpenVPN:
		if m.Protocol.Type != model.ProtoOpenVPN {
			return "protocol"
		}
		if !slices.Contains(features, model.VPNOpenVPNFeature) {
			return "feature:" + model.VPNOpenVPNFeature
		}
		if m.Protocol.OVPNTLSServerKey == "" {
			return "tlskey"
		}
		// DCO is fail-closed like the base capability: an inbound
		// with the knob on is held back from nodes whose kernel
		// lacks the ovpn_dco_v2 module (the agent advertises
		// vpn-openvpn-dco-v1 only when it is loaded), because the
		// daemon would fail to start there.
		if m.Protocol.OVPNDCO && !slices.Contains(features, model.VPNOpenVPNDCOFeature) {
			return "feature:" + model.VPNOpenVPNDCOFeature
		}
	case model.CoreWireGuard:
		if m.Protocol.Type != model.ProtoWireGuard {
			return "protocol"
		}
		if !slices.Contains(features, model.VPNWireGuardFeature) {
			return "feature:" + model.VPNWireGuardFeature
		}
		if m.Protocol.WGServerPrivateKey == "" {
			return "wgkey"
		}
	}
	return ""
}

// recordDispatchBlocks persists the block codes a spec build computed
// for one node onto the inbound rows, clearing codes for inbounds
// that are dispatched again. Best-effort: a write failure is logged,
// never failed into Publish — the spec itself is unaffected.
func (s *Server) recordDispatchBlocks(nodeID string, blocks map[string]string) {
	var rows []store.Inbound
	if err := s.st.DB.Select("id", "dispatch_block").
		Where("node_id = ? AND core IN ?", nodeID, []model.CoreType{model.CoreStrongswan, model.CoreOpenVPN, model.CoreWireGuard}).
		Find(&rows).Error; err != nil {
		s.log.Error("record dispatch blocks", "node", nodeID, "err", err)
		return
	}
	for _, r := range rows {
		if want := blocks[r.ID]; want != r.DispatchBlock {
			if err := s.st.DB.Model(&store.Inbound{}).Where("id = ?", r.ID).
				Update("dispatch_block", want).Error; err != nil {
				s.log.Error("record dispatch block", "inbound", r.ID, "err", err)
			}
		}
	}
}
