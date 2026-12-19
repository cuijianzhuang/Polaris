package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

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

// vpnOpenVPNSupported gates the vpn-openvpn-v1 advertisement (design
// openvpn-module D9, vpn-binary-distribution §5): the capability is
// advertised only when a usable openvpn (>= 2.5) and a tun device are
// present on a Linux node — the binary coming either from a self-built
// version directory (checked with the same --version parse as the
// system track) or, during the coexistence phase, from the node's
// system package.
func vpnOpenVPNSupported(coresDir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if bin, ok := selfBuiltOpenVPNBinary(coresDir); ok && statTun() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		major, minor, err := openvpnVersion(ctx, bin)
		cancel()
		if err == nil && (major > 2 || major == 2 && minor >= 5) {
			return true
		}
	}
	return openvpnSupported()
}

// selfBuiltOpenVPNBinary returns the openvpn binary of an installed
// self-built version directory: the "current" link target first,
// then any installed version directory.
func selfBuiltOpenVPNBinary(coresDir string) (string, bool) {
	if coresDir == "" {
		return "", false
	}
	base := filepath.Join(coresDir, string(model.CoreOpenVPN))
	if p := filepath.Join(base, "current", "openvpn"); statFile(p) {
		return p, true
	}
	ents, err := os.ReadDir(base)
	if err != nil {
		return "", false
	}
	for _, e := range ents {
		if e.IsDir() {
			if p := filepath.Join(base, e.Name(), "openvpn"); statFile(p) {
				return p, true
			}
		}
	}
	return "", false
}

// dcoModuleLoaded reports whether an OpenVPN DCO kernel module
// is loaded on this node: the mainline "ovpn" module (Linux
// 6.16+, paired with OpenVPN 2.7+) or the out-of-tree
// ovpn-dco-v2 (module ovpn_dco_v2, paired with OpenVPN 2.6).
// Either witness advertises the capability; the pairing matters
// — a 2.7 binary cannot use ovpn_dco_v2 and a 2.6 binary cannot
// use ovpn — so the node's default OpenVPN version must match
// its module (docs/user-guide/vpn.md).
// Probe choice, fail-closed: a loaded module appears both as a
// /sys/module/<name> directory and as a line in /proc/modules;
// either witness is accepted. modinfo is deliberately NOT used —
// it answers "the module file exists on disk", and a module that
// is merely installable cannot serve DCO until it is actually
// loaded (an admin can `modprobe ovpn` to make the node
// eligible). A variable so tests can substitute a fake.
var dcoModuleLoaded = func() bool {
	for _, name := range []string{"ovpn", "ovpn_dco_v2", "ovpn_dco"} {
		if st, err := os.Stat(filepath.Join("/sys/module", name)); err == nil && st.IsDir() {
			return true
		}
	}
	data, err := os.ReadFile("/proc/modules")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 0 && (f[0] == "ovpn" || f[0] == "ovpn_dco_v2" || f[0] == "ovpn_dco") {
			return true
		}
	}
	return false
}

// vpnOpenVPNDCOSupported gates the vpn-openvpn-dco-v1
// advertisement: Linux node with the DCO kernel module loaded. The
// base OpenVPN capability is gated separately (vpn-openvpn-v1);
// the panel requires both before dispatching a DCO inbound.
func vpnOpenVPNDCOSupported() bool {
	return runtime.GOOS == "linux" && dcoModuleLoaded()
}

// wgModuleLoaded reports whether the kernel WireGuard module is
// loaded on this node, using the same two witnesses as
// dcoModuleLoaded (a /sys/module directory, or a line in
// /proc/modules). A variable so tests can substitute a fake.
var wgModuleLoaded = func() bool {
	if st, err := os.Stat("/sys/module/wireguard"); err == nil && st.IsDir() {
		return true
	}
	data, err := os.ReadFile("/proc/modules")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == "wireguard" {
			return true
		}
	}
	return false
}

// vpnWireGuardSupported gates the vpn-wireguard-v1 advertisement
// (design wireguard-mesh §3): advertised only when a data plane
// actually exists on this Linux node — the kernel WireGuard
// module, or the wireguard-go userspace fallback (a binary in the
// managed cores tree or on PATH, plus the /dev/net/tun device it
// binds to). Advertising without a data plane would repeat the
// #652 failure shape: inbounds dispatched to a node that can never
// serve them.
func vpnWireGuardSupported(coresDir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if wgModuleLoaded() {
		return true
	}
	if !statTun() {
		return false
	}
	if _, err := os.Stat(filepath.Join(coresDir, "wireguard", "current", "wireguard-go")); err == nil {
		return true
	}
	_, err := exec.LookPath("wireguard-go")
	return err == nil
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
