package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// WireGuard capability (vpn-wireguard-v1) is fail-closed (design
// wireguard-mesh §3): advertised only when a data plane exists —
// the kernel module, or wireguard-go plus a tun device.
func TestWGFeatureGate(t *testing.T) {
	oldMod, oldTun := wgModuleLoaded, statTun
	t.Cleanup(func() { wgModuleLoaded, statTun = oldMod, oldTun })

	wgModuleLoaded = func() bool { return false }
	statTun = func() bool { return false }
	if vpnWireGuardSupported(t.TempDir()) {
		t.Fatal("no module, no tun: WireGuard reported supported")
	}
	a := &Agent{}
	for _, f := range a.featureSet() {
		if f == model.VPNWireGuardFeature {
			t.Fatal("no data plane: featureSet advertises vpn-wireguard-v1")
		}
	}

	// Kernel module path.
	wgModuleLoaded = func() bool { return true }
	if !vpnWireGuardSupported(t.TempDir()) {
		t.Fatal("module loaded: WireGuard reported unsupported")
	}
	found := false
	for _, f := range a.featureSet() {
		if f == model.VPNWireGuardFeature {
			found = true
		}
	}
	if !found {
		t.Fatal("module loaded: featureSet does not advertise vpn-wireguard-v1")
	}

	// Userspace fallback: no module, but a tun device and a
	// wireguard-go binary in the managed cores tree.
	wgModuleLoaded = func() bool { return false }
	statTun = func() bool { return true }
	dir := t.TempDir()
	binDir := filepath.Join(dir, "wireguard", "current")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if vpnWireGuardSupported(dir) {
		t.Fatal("tun but no wireguard-go anywhere: reported supported")
	}
	if err := os.WriteFile(filepath.Join(binDir, "wireguard-go"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !vpnWireGuardSupported(dir) {
		t.Fatal("tun + managed wireguard-go: reported unsupported")
	}
	// Without the tun device the fallback is unusable.
	statTun = func() bool { return false }
	if vpnWireGuardSupported(dir) {
		t.Fatal("wireguard-go but no tun device: reported supported")
	}
}
