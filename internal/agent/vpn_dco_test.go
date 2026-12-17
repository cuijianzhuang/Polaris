package agent

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// DCO capability (vpn-openvpn-dco-v1) is fail-closed: the agent
// advertises it only when the probe sees the ovpn_dco_v2 kernel
// module loaded.
func TestVPNDCOFeatureGate(t *testing.T) {
	old := dcoModuleLoaded
	t.Cleanup(func() { dcoModuleLoaded = old })

	dcoModuleLoaded = func() bool { return false }
	if vpnOpenVPNDCOSupported() {
		t.Fatal("module not loaded: DCO reported supported")
	}
	a := &Agent{}
	for _, f := range a.featureSet() {
		if f == model.VPNOpenVPNDCOFeature {
			t.Fatal("module not loaded: featureSet advertises vpn-openvpn-dco-v1")
		}
	}

	dcoModuleLoaded = func() bool { return true }
	if !vpnOpenVPNDCOSupported() {
		t.Fatal("module loaded: DCO reported unsupported")
	}
	found := false
	for _, f := range a.featureSet() {
		if f == model.VPNOpenVPNDCOFeature {
			found = true
		}
	}
	if !found {
		t.Fatal("module loaded: featureSet does not advertise vpn-openvpn-dco-v1")
	}
}
