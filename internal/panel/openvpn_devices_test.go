package panel

import "testing"

// Batch 0 of the OpenVPN device dimension (design openvpn-devices)
// registers the per-user device cap: seeded at 5, editable through
// the settings API, and resolved by ovpnMaxDevicesPerUser with the
// "0 or negative means unlimited" convention. Nothing enforces the
// cap yet — that lands with multi-device issuance in batch 1.
func TestOVPNMaxDevicesSettingRegistered(t *testing.T) {
	if got := defaultSettings[ovpnMaxDevicesSetting]; got != "5" {
		t.Fatalf("defaultSettings[%q] = %q, want \"5\"", ovpnMaxDevicesSetting, got)
	}
	if !editableSettings[ovpnMaxDevicesSetting] {
		t.Fatalf("%q missing from editableSettings", ovpnMaxDevicesSetting)
	}

	s := newTestServer(t) // New ran seed once
	if got := s.st.GetSetting(ovpnMaxDevicesSetting, ""); got != "5" {
		t.Fatalf("seeded %q = %q, want \"5\"", ovpnMaxDevicesSetting, got)
	}
	if got := s.ovpnMaxDevicesPerUser(); got != ovpnMaxDevicesDefault {
		t.Fatalf("ovpnMaxDevicesPerUser() = %d, want %d", got, ovpnMaxDevicesDefault)
	}

	for value, want := range map[string]int{"3": 3, "0": 0, "-1": -1, "junk": ovpnMaxDevicesDefault} {
		if err := s.st.SetSetting(ovpnMaxDevicesSetting, value); err != nil {
			t.Fatal(err)
		}
		if got := s.ovpnMaxDevicesPerUser(); got != want {
			t.Fatalf("setting %q: ovpnMaxDevicesPerUser() = %d, want %d", value, got, want)
		}
	}
}
