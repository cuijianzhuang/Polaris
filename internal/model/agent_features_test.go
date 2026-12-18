package model

import "testing"

func TestAgentFeaturesRegistered(t *testing.T) {
	// Every *Feature constant declared in this package must be listed
	// here AND in AgentFeatures. The two lists are kept in sync by hand
	// on purpose: when you add a new feature constant, append it to
	// AgentFeatures (agent_features.go) and to the want list below in
	// the same change. A constant missing from AgentFeatures is worse
	// than a compile error — the agent's featureSet iterates the table,
	// so the feature is silently never advertised, and the panel's
	// IsAgentFeature allowlist rejects it too (this is how
	// vpn-openvpn-v1 stayed undeliverable from its launch until the
	// omission was found in production). The length check catches a
	// constant added to the table but not to this test, and vice versa.
	want := []string{
		WebsiteFeature,
		RelayAccessFeature,
		OutboundIPFeature,
		SnellUsersFeature,
		SnellPSKFeature,
		AgentRollbackFeature,
		RouteTraceFeature,
		MediaCheckFeature,
		UnlockFeature,
		UnlockStatusFeature,
		UnlockProxyFeature,
		RouteTraceToolFeature,
		ManagedTunnelFeature,
		RemoteTunnelFeature,
		MuxFeature,
		RelayBusinessFeature,
		SingboxRelayBusinessFeature,
		ExtendedRelayBusinessFeature,
		GameTimeFeature,
		VPNIKEv2Feature,
		VPNL2TPFeature,
		VPNOpenVPNFeature,
		VPNOpenVPNDCOFeature,
		VPNWireGuardFeature,
	}
	if len(AgentFeatures) != len(want) {
		t.Errorf("len(AgentFeatures) = %d, want %d: table and this test have drifted", len(AgentFeatures), len(want))
	}
	for _, w := range want {
		if !IsAgentFeature(w) {
			t.Errorf("feature %q missing from AgentFeatures", w)
		}
	}
	for _, f := range AgentFeatures {
		if !IsAgentFeature(f) {
			t.Errorf("IsAgentFeature(%q) = false", f)
		}
	}
	if IsAgentFeature("not-a-feature") {
		t.Error("IsAgentFeature accepted an unknown feature")
	}
}
