package model

import (
	"strings"
	"testing"
)

// Every entry of the server forbidden list must be rejected, with
// the error pointing at the offending line.
func TestOVPNServerDirectivesForbidden(t *testing.T) {
	for name := range ovpnServerForbiddenDirectives {
		text := "verb 4\n" + name + " something\n"
		err := ValidateOVPNServerDirectives(text)
		if err == nil {
			t.Errorf("server directive %q accepted, want rejection", name)
			continue
		}
		if !strings.Contains(err.Error(), "第 2 行") || !strings.Contains(err.Error(), name) {
			t.Errorf("server directive %q: error %q does not name line 2 and the directive", name, err)
		}
	}
	// Case-insensitive and block-tag forms are rejected too.
	for _, text := range []string{"PORT 1195\n", "Management 127.0.0.1 7505\n", "<ca>\nx\n</ca>\n"} {
		if err := ValidateOVPNServerDirectives(text); err == nil {
			t.Errorf("server directives %q accepted, want rejection", text)
		}
	}
}

// Every entry of the client forbidden list must be rejected,
// including the inline key-material block tags.
func TestOVPNClientDirectivesForbidden(t *testing.T) {
	for name := range ovpnClientForbiddenDirectives {
		text := "# comment\n" + name + " something\n"
		err := ValidateOVPNClientDirectives(text)
		if err == nil {
			t.Errorf("client directive %q accepted, want rejection", name)
			continue
		}
		if !strings.Contains(err.Error(), "第 2 行") || !strings.Contains(err.Error(), name) {
			t.Errorf("client directive %q: error %q does not name line 2 and the directive", name, err)
		}
	}
	for tag := range ovpnKeyMaterialBlocks {
		text := "<" + tag + ">\nx\n</" + tag + ">\n"
		if err := ValidateOVPNClientDirectives(text); err == nil {
			t.Errorf("client block <%s> accepted, want rejection", tag)
		}
	}
	// auth-user-pass is rendering-controlled: forbidden even bare.
	if err := ValidateOVPNClientDirectives("auth-user-pass\n"); err == nil {
		t.Error("client auth-user-pass accepted, want rejection")
	}
}

// Benign directives, comments and blank lines pass on both sides.
func TestOVPNDirectivesAllowed(t *testing.T) {
	server := "\n# a comment\n; another comment\nverb 4\npush \"route 10.99.0.0 255.255.255.0\"\nkeepalive 10 60\nmute 20\n"
	if err := ValidateOVPNServerDirectives(server); err != nil {
		t.Fatalf("server directives rejected: %v", err)
	}
	client := "\n# comment\nverb 4\nmute 10\nconnect-retry 2 30\nroute-delay 2\n"
	if err := ValidateOVPNClientDirectives(client); err != nil {
		t.Fatalf("client directives rejected: %v", err)
	}
	if err := ValidateOVPNServerDirectives(""); err != nil {
		t.Fatalf("empty server directives rejected: %v", err)
	}
	if err := ValidateOVPNClientDirectives(""); err != nil {
		t.Fatalf("empty client directives rejected: %v", err)
	}
}

// The inbound Validate hook wires both blocks in for openvpn only.
func TestInboundValidateOVPNDirectives(t *testing.T) {
	in := &Inbound{Tag: "x", Port: 1194, Protocol: ProtocolSpec{
		Type: ProtoOpenVPN, OVPNClientExtra: "remote 1.2.3.4 1194\n",
	}}
	if err := in.Validate(); err == nil || !strings.Contains(err.Error(), "remote") {
		t.Fatalf("Validate = %v, want the client remote rejection", err)
	}
	in.Protocol.OVPNClientExtra = ""
	in.Protocol.OVPNServerDirectives = "daemon\n"
	if err := in.Validate(); err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Fatalf("Validate = %v, want the server daemon rejection", err)
	}
	in.Protocol.OVPNServerDirectives = "verb 4\n"
	if err := in.Validate(); err != nil {
		t.Fatalf("Validate with benign directives = %v", err)
	}
}
