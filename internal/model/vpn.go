package model

// Agent feature flags for the traditional VPN protocols (design
// vpn-protocols D2): the agent advertises each only when the node's
// system packages can actually serve it, and the panel fails closed
// (never dispatches the inbound) when the flag is absent.
const (
	VPNIKEv2Feature = "vpn-ikev2-v1"
	VPNL2TPFeature  = "vpn-l2tp-v1"
	// VPNOpenVPNFeature gates OpenVPN inbounds: the agent advertises
	// it only when a usable openvpn binary (>= 2.5) and a tun device
	// are present on the node (design openvpn-module D9).
	VPNOpenVPNFeature = "vpn-openvpn-v1"
	// VPNOpenVPNDCOFeature gates OpenVPN inbounds that enable DCO
	// (data-channel offload): the agent advertises it only when the
	// ovpn_dco_v2 kernel module is loaded on the node, and the panel
	// fails closed (never dispatches a DCO inbound) when the flag is
	// absent — openvpn would otherwise die on the missing module.
	VPNOpenVPNDCOFeature = "vpn-openvpn-dco-v1"
	// VPNWireGuardFeature gates WireGuard mesh inbounds (design
	// wireguard-mesh §8): the agent advertises it only when the node
	// can actually serve a wg interface — the kernel WireGuard
	// module is loaded, or a wireguard-go binary is present together
	// with a tun device — and the panel fails closed (never
	// dispatches the inbound) when the flag is absent.
	VPNWireGuardFeature = "vpn-wireguard-v1"
)
