package agent

import (
	"os/exec"
	"runtime"
)

// vpnIKEv2Supported gates the vpn-ikev2-v1 advertisement (design
// vpn-protocols D2): strongSwan ships as a node system package, not a
// panel-managed binary, so the agent advertises the capability only
// when charon and swanctl are actually present on a Linux node.
func vpnIKEv2Supported() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	// charon hides in the ipsec libexec dir on Debian / Ubuntu, so it
	// goes through the resolver, not a bare PATH lookup.
	if _, err := charonPath(); err != nil {
		return false
	}
	_, err := exec.LookPath("swanctl")
	return err == nil
}

// vpnL2TPSupported gates the vpn-l2tp-v1 advertisement: on top of the
// IKEv2 requirements, the L2TP data plane needs xl2tpd and pppd.
func vpnL2TPSupported() bool {
	if !vpnIKEv2Supported() {
		return false
	}
	for _, n := range []string{"xl2tpd", "pppd"} {
		if _, err := exec.LookPath(n); err != nil {
			return false
		}
	}
	return true
}
