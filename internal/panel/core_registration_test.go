package panel

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Every core the panel offers in its install dialog must be
// registered in the panel binary itself: capabilities drive install
// validation, and a missing blank import surfaces only as an
// "unknown core" error when an admin clicks install (the openvpn
// adapter shipped registered in the agent but not here).
func TestPanelRegistersEveryCore(t *testing.T) {
	for _, typ := range []model.CoreType{
		model.CoreXray, model.CoreSingbox, model.CoreMihomo, model.CoreHysteria,
		model.CoreForwarder, model.CoreCaddy, model.CoreCloudflared, model.CoreGost,
		model.CoreStrongswan, model.CoreOpenVPN, model.CoreWireGuard,
	} {
		if _, ok := core.Capabilities(typ, "system"); !ok {
			t.Fatalf("core %s is not registered in the panel", typ)
		}
	}
	// The exact flow from the bug report: installing the openvpn
	// system package on a node must pass capability validation.
	if _, code, err := newTestServer(t).setCoreVersion("missing-node", model.CoreOpenVPN, "system", false); err == nil || code != 404 {
		t.Fatalf("expected node-not-found (validation passed), got code=%d err=%v", code, err)
	}
	// Same for WireGuard: both the system data plane and the pinned
	// self-built wireguard-go version must pass validation.
	for _, v := range []string{"system", "0.0.20250522"} {
		if _, code, err := newTestServer(t).setCoreVersion("missing-node", model.CoreWireGuard, v, false); err == nil || code != 404 {
			t.Fatalf("wireguard %s: expected node-not-found (validation passed), got code=%d err=%v", v, code, err)
		}
	}
}
