package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// vpnIKEv2Supported gates the vpn-ikev2-v1 advertisement (design
// vpn-protocols D2, vpn-binary-distribution §5): the capability is
// advertised only when a usable strongSwan is actually present on a
// Linux node — either a complete self-built version directory
// (charon + swanctl under cores/strongswan/<version>/), or, during
// the coexistence phase, the node's system packages.
func vpnIKEv2Supported(coresDir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if selfBuiltStrongswanUsable(coresDir) {
		return true
	}
	// charon hides in the ipsec libexec dir on Debian / Ubuntu, so it
	// goes through the resolver, not a bare PATH lookup.
	if _, err := charonPath(); err != nil {
		return false
	}
	_, err := exec.LookPath("swanctl")
	return err == nil
}

// selfBuiltStrongswanUsable reports whether any installed self-built
// strongSwan version directory is complete (charon + swanctl).
func selfBuiltStrongswanUsable(coresDir string) bool {
	if coresDir == "" {
		return false
	}
	base := filepath.Join(coresDir, string(model.CoreStrongswan))
	ents, err := os.ReadDir(base)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if e.IsDir() && strongswanVersionDirUsable(filepath.Join(base, e.Name())) {
			return true
		}
	}
	return false
}

// vpnL2TPSupported gates the vpn-l2tp-v1 advertisement: on top of the
// IKEv2 requirements, the L2TP data plane needs xl2tpd and pppd,
// which remain system packages (design vpn-binary-distribution §8).
func vpnL2TPSupported(coresDir string) bool {
	if !vpnIKEv2Supported(coresDir) {
		return false
	}
	for _, n := range []string{"xl2tpd", "pppd"} {
		if _, err := exec.LookPath(n); err != nil {
			return false
		}
	}
	return true
}
