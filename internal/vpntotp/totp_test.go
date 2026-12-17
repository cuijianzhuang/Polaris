package vpntotp

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 test vector secret: ASCII "12345678901234567890" in
// base32. At T=59s (step 1) the SHA-1 code truncated to 6 digits is
// 287082 (the RFC's 8-digit value is 94287082).
const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func TestRFCVector(t *testing.T) {
	code, err := Code(rfcSecret, time.Unix(59, 0))
	if err != nil {
		t.Fatal(err)
	}
	if code != "287082" {
		t.Fatalf("code = %s, want RFC 6238 step-1 value 287082", code)
	}
}

func TestGenerateSecretRoundTrip(t *testing.T) {
	s, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 32 {
		t.Fatalf("secret len = %d, want 32 base32 chars (160 bits)", len(s))
	}
	now := time.Unix(1_700_000_000, 0)
	code, err := Code(s, now)
	if err != nil {
		t.Fatal(err)
	}
	if !Validate(s, code, now) {
		t.Fatal("freshly generated code does not validate")
	}
	if !strings.HasPrefix(OTPAuthURL("Polaris", "alice-vpn", s), "otpauth://totp/Polaris:alice-vpn?") {
		t.Fatalf("otpauth URL malformed: %s", OTPAuthURL("Polaris", "alice-vpn", s))
	}
}

func TestWindowTolerance(t *testing.T) {
	now := time.Unix(1_700_000_010, 0) // mid-step
	step := now.Unix() / Period
	for _, tc := range []struct {
		name string
		at   int64
		ok   bool
	}{
		{"current step", step, true},
		{"previous step", step - 1, true},
		{"next step", step + 1, true},
		{"two steps back (expired)", step - 2, false},
		{"two steps ahead", step + 2, false},
	} {
		code, err := CodeAt(rfcSecret, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		gotStep, ok := MatchStep(rfcSecret, code, now)
		if ok != tc.ok {
			t.Errorf("%s: MatchStep ok = %v, want %v", tc.name, ok, tc.ok)
		}
		if ok && gotStep != tc.at {
			t.Errorf("%s: matched step = %d, want %d", tc.name, gotStep, tc.at)
		}
	}
}

func TestMatchStepRejectsMalformed(t *testing.T) {
	now := time.Unix(1_700_000_010, 0)
	for _, code := range []string{"", "12345", "1234567", "abcdef", "12345 "} {
		if _, ok := MatchStep(rfcSecret, code, now); ok {
			t.Errorf("code %q must not match", code)
		}
	}
	if _, ok := MatchStep("!!!not-base32!!!", "123456", now); ok {
		t.Error("undecodable secret must not match")
	}
	if _, ok := MatchStep(rfcSecret, "000000", now); ok {
		// 000000 is only acceptable if it genuinely is a step code.
		if c, _ := CodeAt(rfcSecret, now.Unix()/Period); c != "000000" {
			t.Error("wrong code matched")
		}
	}
}

func TestSplitField(t *testing.T) {
	for _, tc := range []struct {
		field, pw, code string
		ok              bool
	}{
		{"secret-1" + "123456", "secret-1", "123456", true},
		// Password itself ends in digits: the code is still exactly
		// the trailing 6 digits after the full password.
		{"pass123" + "654321", "pass123", "654321", true},
		{"123456", "", "", false},         // code only, no password
		{"short", "", "", false},          // too short entirely
		{"secret-1abcdef", "", "", false}, // tail not digits
		{"secret-11234", "", "", false},   // tail has a '-' inside the last 6
		{"a123456", "a", "123456", true},  // minimal 1-char password
	} {
		pw, code, ok := SplitField(tc.field)
		if ok != tc.ok || pw != tc.pw || code != tc.code {
			t.Errorf("SplitField(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.field, pw, code, ok, tc.pw, tc.code, tc.ok)
		}
	}
}
