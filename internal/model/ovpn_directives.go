package model

import (
	"fmt"
	"strings"
)

// Custom OpenVPN directives (ovpn enhancement: directives
// passthrough). An administrator may append raw directives to the
// rendered server.conf (OVPNServerDirectives) and to every assembled
// client profile (OVPNClientExtra) as an escape hatch for options
// the declarative form does not model. Because the text lands
// verbatim in a daemon config / a served profile, save time rejects
// any line whose directive would fight the panel's own rendering,
// take over key material, or hand the daemon a script/plugin hook.
// The lists below are deliberately conservative: a forbidden entry
// can be revisited, but a missed one can silently break (or own)
// the tunnel.

// ovpnServerForbiddenDirectives must never appear in the
// server-side append block:
//   - port / proto / dev / dev-type / local: the listener identity
//     is rendered from the inbound's port, transport and listen
//     address; a second copy would silently override it.
//   - ca / cert / key / dh / crl-verify / tls-crypt / tls-crypt-v2 /
//     tls-auth: key and trust material is panel-managed (CA, server
//     certificate, CRL, tls-crypt-v2 server key); overriding it
//     breaks every issued client or swaps the trust anchor.
//   - server / server-ipv6: the address pool comes from VPNPoolV4 /
//     VPNPoolV6 and drives NAT, CCD allocation and metering.
//   - management: the panel owns the management socket (session
//     feed, bytecount metering, kills).
//   - status / log / log-append / daemon / writepid: daemon output
//     and lifecycle belong to the supervising process and its log
//     store; a daemonised or self-logging openvpn escapes both.
//   - plugin / script-security and the script hooks
//     (auth-user-pass-verify, client-connect / client-disconnect,
//     up, down, route-up, route-pre-down, ipchange, learn-address,
//     tls-verify): arbitrary code execution on the node is never
//     reachable from a form field; certpass auth in particular is
//     rendered by the panel itself.
var ovpnServerForbiddenDirectives = map[string]bool{
	"port": true, "proto": true, "dev": true, "dev-type": true, "local": true,
	"ca": true, "cert": true, "key": true, "dh": true, "crl-verify": true,
	"tls-crypt": true, "tls-crypt-v2": true, "tls-auth": true,
	"server": true, "server-ipv6": true,
	"management": true,
	"status":     true, "log": true, "log-append": true, "daemon": true, "writepid": true,
	"plugin": true, "script-security": true,
	"auth-user-pass-verify": true,
	"client-connect":        true, "client-disconnect": true,
	"up": true, "down": true, "route-up": true, "route-pre-down": true,
	"ipchange": true, "learn-address": true, "tls-verify": true,
}

// ovpnClientForbiddenDirectives must never appear in the client
// append block of a served profile:
//   - ca / cert / key / tls-crypt / tls-crypt-v2 / tls-auth /
//     pkcs12 / secret / extra-certs: the profile's key material is
//     inlined by the assembly path per user; an appended copy (as a
//     directive or an inline <…> block) would replace the user's own
//     certificate or the tls-crypt-v2 client key.
//   - remote / dev / dev-type / proto: the endpoint and tunnel
//     identity are rendered from the node and inbound; a second
//     remote silently redirects the client elsewhere.
//   - auth-user-pass: whether the client prompts for credentials is
//     decided by the inbound's auth mode rendering, not by appended
//     text (a stray copy would make cert-only profiles prompt, or
//     pair with a credentials file).
//   - plugin / script-security and the script hooks (up, down,
//     route-up, route-pre-down, ipchange, learn-address,
//     tls-verify): a served profile must never carry code-execution
//     hooks onto the user's device.
var ovpnClientForbiddenDirectives = map[string]bool{
	"ca": true, "cert": true, "key": true,
	"tls-crypt": true, "tls-crypt-v2": true, "tls-auth": true,
	"pkcs12": true, "secret": true, "extra-certs": true,
	"remote": true, "dev": true, "dev-type": true, "proto": true,
	"auth-user-pass": true,
	"plugin":         true, "script-security": true,
	"up": true, "down": true, "route-up": true, "route-pre-down": true,
	"ipchange": true, "learn-address": true, "tls-verify": true,
}

// ovpnKeyMaterialBlocks are the inline <…> blocks whose client-side
// form carries key material; the block tag itself is rejected even
// though the bare directive list above already covers the matching
// directive names.
var ovpnKeyMaterialBlocks = map[string]bool{
	"ca": true, "cert": true, "key": true,
	"tls-crypt": true, "tls-crypt-v2": true, "tls-auth": true,
	"pkcs12": true, "secret": true, "extra-certs": true,
}

// validateOVPNDirectives checks one append block line by line
// against a forbidden set. Blank lines and # / ; comment lines are
// allowed; the first whitespace-separated token of any other line is
// the directive name. An inline block opener (<ca>, <tls-crypt-v2>,
// …) is checked by its tag name against both the forbidden set and,
// for client blocks, the key-material block set. The error names the
// offending line number and directive so the form can point at it.
func validateOVPNDirectives(kind, text string, forbidden map[string]bool, client bool) error {
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		name := line
		if strings.HasPrefix(line, "<") {
			// Inline block tag: <ca>, </ca>, <tls-crypt-v2>.
			tag := strings.TrimPrefix(line, "<")
			tag = strings.TrimPrefix(tag, "/")
			if j := strings.IndexAny(tag, "> \t"); j >= 0 {
				tag = tag[:j]
			}
			name = strings.ToLower(tag)
			if forbidden[name] || (client && ovpnKeyMaterialBlocks[name]) {
				return fmt.Errorf("%s 第 %d 行：指令 <%s> 在附加指令中被禁止（与面板渲染冲突或涉及密钥材料）", kind, i+1, name)
			}
			continue
		}
		if j := strings.IndexAny(line, " \t"); j >= 0 {
			name = line[:j]
		}
		name = strings.ToLower(name)
		if forbidden[name] {
			return fmt.Errorf("%s 第 %d 行：指令 %s 在附加指令中被禁止（与面板渲染冲突或涉及密钥/脚本）", kind, i+1, name)
		}
	}
	return nil
}

// ValidateOVPNServerDirectives checks the server.conf append block.
func ValidateOVPNServerDirectives(text string) error {
	return validateOVPNDirectives("服务端附加指令", text, ovpnServerForbiddenDirectives, false)
}

// ValidateOVPNClientDirectives checks the client profile append block.
func ValidateOVPNClientDirectives(text string) error {
	return validateOVPNDirectives("客户端追加段", text, ovpnClientForbiddenDirectives, true)
}
