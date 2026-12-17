// Package vpntotp is the small, stdlib-only TOTP (RFC 6238)
// implementation behind OpenVPN certificate+password second-factor
// authentication (design: ovpn-totp). It is shared by the panel
// (self-service binding in the user center) and the node-side
// auth-user-pass-verify helper (polaris-agent ovpn-auth), so both
// ends agree byte-for-byte on generation, the ±1-step acceptance
// window and the password-field splitting rule.
//
// The client has no separate MFA prompt: the user types their VPN
// password immediately followed by the 6-digit code into the single
// password field ("password" + "123456", no separator). The verify
// side splits the trailing 6 digits off as the code and treats the
// rest as the real password — see SplitField.
package vpntotp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Period is the TOTP time step, in seconds (the RFC 6238 default
// every authenticator app assumes).
const Period = 30

// Digits is the code length rendered and accepted.
const Digits = 6

var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateSecret returns a fresh random base32 secret (160 bits,
// the size authenticator apps and RFC 4226 recommend for SHA-1).
func GenerateSecret() (string, error) {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return encoding.EncodeToString(b[:]), nil
}

// OTPAuthURL renders the standard otpauth:// URI a binding page
// shows as a QR code / manual-entry secret.
func OTPAuthURL(issuer, account, secret string) string {
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(Digits))
	q.Set("period", fmt.Sprint(Period))
	label := url.PathEscape(issuer + ":" + account)
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// decodeSecret parses a base32 secret, tolerating the spaces and
// lower case users (and some authenticator exports) introduce.
func decodeSecret(secret string) ([]byte, error) {
	s := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		if r >= 'a' && r <= 'z' {
			return r - 'a' + 'A'
		}
		return r
	}, secret)
	return encoding.DecodeString(s)
}

// CodeAt returns the code for one absolute time step.
func CodeAt(secret string, step int64) (string, error) {
	key, err := decodeSecret(secret)
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := (uint32(sum[off])&0x7f)<<24 | uint32(sum[off+1])<<16 | uint32(sum[off+2])<<8 | uint32(sum[off+3])
	return fmt.Sprintf("%0*d", Digits, v%1_000_000), nil
}

// Code returns the code for the step containing t.
func Code(secret string, t time.Time) (string, error) {
	return CodeAt(secret, t.Unix()/Period)
}

// MatchStep reports whether code is a valid code for secret in the
// step containing t or either neighbouring step (±1 step of clock
// skew tolerance), returning the matched step. The step is what
// replay protection keys on: a step whose code was already accepted
// must never authenticate again.
func MatchStep(secret, code string, t time.Time) (int64, bool) {
	if len(code) != Digits {
		return 0, false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	cur := t.Unix() / Period
	for _, step := range []int64{cur, cur - 1, cur + 1} {
		want, err := CodeAt(secret, step)
		if err != nil {
			return 0, false
		}
		if subtle.ConstantTimeCompare([]byte(code), []byte(want)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// Validate is MatchStep without the step, for callers (the binding
// flow) that do not track replay.
func Validate(secret, code string, t time.Time) bool {
	_, ok := MatchStep(secret, code, t)
	return ok
}

// SplitField splits a combined password field into the real
// password and the trailing TOTP code. ok is false when the field
// cannot carry a code at all: too short to hold a password plus 6
// digits, or the last 6 characters are not all digits. A password
// that itself ends in digits is unambiguous under this rule — the
// user appends the code after the full password, so the split is
// always exactly the trailing 6 digits.
func SplitField(field string) (password, code string, ok bool) {
	if len(field) <= Digits {
		return "", "", false
	}
	code = field[len(field)-Digits:]
	for _, r := range code {
		if r < '0' || r > '9' {
			return "", "", false
		}
	}
	return field[:len(field)-Digits], code, true
}
