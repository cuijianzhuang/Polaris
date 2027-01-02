package vpnexport

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// VPN client-config export builders and the protocol format matrix.
// The serving surfaces are tested in package panel.

func TestVPNExportFormatsMatrix(t *testing.T) {
	want := map[model.Protocol][]string{
		model.ProtoIKEv2:   {"mobileconfig", "sswan", "ps1", "txt"},
		model.ProtoL2TP:    {"mobileconfig", "ps1", "txt"},
		model.ProtoIPSec:   {"mobileconfig", "txt"},
		model.ProtoOpenVPN: {"ovpn"},
		model.ProtoVLESS:   nil,
	}
	for proto, formats := range want {
		got := Formats(proto)
		if len(got) != len(formats) {
			t.Fatalf("%s: got %v, want %v", proto, got, formats)
		}
		for i := range formats {
			if got[i] != formats[i] {
				t.Fatalf("%s: got %v, want %v", proto, got, formats)
			}
		}
	}
	// XAUTH must never offer a .sswan: the strongSwan Android app
	// only speaks IKEv2 and refuses IKEv1/PSK profiles.
	for _, f := range Formats(model.ProtoIPSec) {
		if f == "sswan" || f == "ps1" {
			t.Fatalf("ipsec must not offer %s", f)
		}
	}
}

func exportFixtureParams() Params {
	return Params{
		NodeName: "line-jp", Tag: "ike-jp", InboundID: "k1",
		Proto: model.ProtoIKEv2, Host: "jp.example.com", RemoteID: "jp.example.com",
		Port: 500, Username: "alice-vpn", Password: "secret-1",
		DNS: []string{"1.1.1.1", "8.8.8.8"},
	}
}

func TestBuildSSWAN(t *testing.T) {
	out, err := BuildSSWAN(exportFixtureParams())
	if err != nil {
		t.Fatal(err)
	}
	var prof sswanProfile
	if err := json.Unmarshal([]byte(out), &prof); err != nil {
		t.Fatalf("sswan is not valid JSON: %v", err)
	}
	if prof.UUID == "" || prof.Name != "line-jp" || prof.Type != "ikev2-eap" {
		t.Fatalf("bad header: %+v", prof)
	}
	if prof.Remote.Addr != "jp.example.com" || prof.Remote.ID != "jp.example.com" || prof.Remote.Port != 0 {
		t.Fatalf("bad remote: %+v", prof.Remote)
	}
	if prof.Local.EAPID != "alice-vpn" || prof.Local.SharedSecret != "secret-1" {
		t.Fatalf("bad local: %+v", prof.Local)
	}
	if prof.IKEProposal != "aes256-sha256-modp2048" || prof.ESPProposal != "aes256gcm16-sha256-modp2048" {
		t.Fatalf("bad proposals: %q / %q", prof.IKEProposal, prof.ESPProposal)
	}
	if len(prof.DNSServers) != 2 {
		t.Fatalf("dns servers lost: %v", prof.DNSServers)
	}
	if prof.Remote.Cert != "" {
		t.Fatal("no cert should be embedded without a self-signed inbound")
	}

	// Self-signed inbound: the server cert is pinned in the profile.
	p := exportFixtureParams()
	p.SelfDER = []byte{0x30, 0x03, 0x02, 0x01, 0x05}
	out, err = BuildSSWAN(p)
	if err != nil {
		t.Fatal(err)
	}
	prof = sswanProfile{}
	if err := json.Unmarshal([]byte(out), &prof); err != nil {
		t.Fatal(err)
	}
	if prof.Remote.Cert != base64.StdEncoding.EncodeToString(p.SelfDER) {
		t.Fatalf("self-signed cert not pinned: %q", prof.Remote.Cert)
	}

	// Non-IKEv2 protocols are rejected.
	p = exportFixtureParams()
	p.Proto = model.ProtoIPSec
	if _, err := BuildSSWAN(p); err == nil {
		t.Fatal("sswan for ipsec must be rejected")
	}
}

func TestBuildWinPS1(t *testing.T) {
	out, err := BuildWinPS1(exportFixtureParams())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Add-VpnConnection", "Ikev2", "jp.example.com",
		"Set-VpnConnectionIPsecConfiguration",
		"GCMAES256", "AES256", "SHA256", "Group14", "PFS2048",
		"EapConfigXmlStream",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("ikev2 ps1 missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "secret-1") {
		t.Fatal("ps1 must not embed the VPN password")
	}

	p := exportFixtureParams()
	p.Proto = model.ProtoL2TP
	p.PSK = "psk-line-1"
	out, err = BuildWinPS1(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Add-VpnConnection", "L2tp", "-L2tpPsk 'psk-line-1'", "MSChapv2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("l2tp ps1 missing %q:\n%s", want, out)
		}
	}

	p.Proto = model.ProtoIPSec
	if _, err := BuildWinPS1(p); err == nil {
		t.Fatal("ps1 for ipsec must be rejected (no native Windows XAUTH client)")
	}
}

func TestBuildParamsTXT(t *testing.T) {
	out := BuildParamsTXT(exportFixtureParams())
	for _, want := range []string{"IKEv2", "jp.example.com", "远程 ID", "alice-vpn", "secret-1", "1.1.1.1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("ikev2 txt missing %q:\n%s", want, out)
		}
	}

	p := exportFixtureParams()
	p.Proto = model.ProtoL2TP
	p.PSK = "psk-line-1"
	out = BuildParamsTXT(p)
	for _, want := range []string{"L2TP/IPsec", "psk-line-1", "alice-vpn", "secret-1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("l2tp txt missing %q:\n%s", want, out)
		}
	}

	p = exportFixtureParams()
	p.Proto = model.ProtoIPSec
	p.PSK = "psk-x"
	p.Group = "grp1"
	out = BuildParamsTXT(p)
	for _, want := range []string{"IPsec (XAUTH)", "grp1", "psk-x", "alice-vpn", "secret-1", "IPSec Xauth PSK"} {
		if !strings.Contains(out, want) {
			t.Fatalf("ipsec txt missing %q:\n%s", want, out)
		}
	}
}

func TestMobileconfigStillHidesPassword(t *testing.T) {
	// The shared params now carry the recovered password for the
	// credential-file formats; the mobileconfig builder must keep
	// ignoring it.
	prof := BuildMobileconfig(exportFixtureParams())
	if strings.Contains(prof, "secret-1") {
		t.Fatal("mobileconfig must never embed the VPN password")
	}
}
