package model

import "testing"

// TestEffectiveOVPNMode pins the per-user override resolution and
// the fixed TOTP rule (ovpn-auth-batch2): a certonly override never
// bypasses an inbound TOTP requirement.
func TestEffectiveOVPNMode(t *testing.T) {
	cases := []struct {
		inbound, override string
		totpRequired      bool
		wantMode          string
		wantTOTP          bool
	}{
		{"certpass", "", false, OVPNModeCertPass, false},
		{"certpass", "certonly", false, OVPNModeCertOnly, false},
		{"certpass", "certpass", false, OVPNModeCertPass, false},
		{"cert", "", false, OVPNModeCertOnly, false},
		{"cert", "certpass", false, OVPNModeCertPass, false},
		{"cert", "certonly", false, OVPNModeCertOnly, false},
		{"cert", "bogus", false, OVPNModeCertOnly, false},
		// TOTP required on a certpass inbound: the certonly override
		// is overridden back to certpass+TOTP.
		{"certpass", "certonly", true, OVPNModeCertPass, true},
		{"certpass", "", true, OVPNModeCertPass, true},
		// TOTP required with a certpass override on a cert-only
		// inbound: TOTP applies to that user.
		{"cert", "certpass", true, OVPNModeCertPass, true},
		// TOTP flag on a cert-only inbound with no password auth at
		// all: nothing to append a code to.
		{"cert", "", true, OVPNModeCertOnly, false},
		{"cert", "certonly", true, OVPNModeCertOnly, false},
	}
	for _, c := range cases {
		p := ProtocolSpec{OVPNMode: c.inbound, OVPNTOTPRequired: c.totpRequired}
		mode, totp := p.EffectiveOVPNMode(c.override)
		if mode != c.wantMode || totp != c.wantTOTP {
			t.Errorf("inbound=%q override=%q totp=%v: got (%q,%v), want (%q,%v)",
				c.inbound, c.override, c.totpRequired, mode, totp, c.wantMode, c.wantTOTP)
		}
	}
}

func TestOVPNLockoutResolution(t *testing.T) {
	intp := func(v int) *int { return &v }
	if th, w, l := (ProtocolSpec{}).OVPNLockout(); th != 5 || w != 10 || l != 15 {
		t.Fatalf("defaults: got %d/%d/%d, want 5/10/15", th, w, l)
	}
	if th, _, _ := (ProtocolSpec{OVPNLockoutThreshold: intp(0)}).OVPNLockout(); th != 0 {
		t.Fatalf("explicit threshold 0 must disable, got %d", th)
	}
	p := ProtocolSpec{OVPNLockoutThreshold: intp(3), OVPNLockoutWindowMin: intp(2), OVPNLockoutMinutes: intp(30)}
	if th, w, l := p.OVPNLockout(); th != 3 || w != 2 || l != 30 {
		t.Fatalf("explicit values: got %d/%d/%d, want 3/2/30", th, w, l)
	}
	// Explicit 0 window / duration fall back to the defaults.
	p = ProtocolSpec{OVPNLockoutWindowMin: intp(0), OVPNLockoutMinutes: intp(0)}
	if _, w, l := p.OVPNLockout(); w != 10 || l != 15 {
		t.Fatalf("zero window/duration must fall back: got %d/%d", w, l)
	}
}
