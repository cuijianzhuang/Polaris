package panel

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/panel/vpnexport"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN multi-remote failover: admin-configured backup entries
// on the inbound are written as extra remote lines after the
// primary remote. Off (the default) the profile must stay
// byte-identical to the historical single-remote output.

func setOVPNMultiRemote(t *testing.T, s *Server, mutate func(*model.ProtocolSpec)) {
	t.Helper()
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&in)
	mutate(&m.Protocol)
	in.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&in).Error; err != nil {
		t.Fatal(err)
	}
}

func assembleFixtureProfile(t *testing.T, s *Server, u *store.User) string {
	t.Helper()
	cert, err := s.activeOVPNCert(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cert == nil {
		if cert, err = s.issueOVPNCert(u); err != nil {
			t.Fatal(err)
		}
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", "n1").Error; err != nil {
		t.Fatal(err)
	}
	profile, err := s.assembleOVPN(u, &in, &node, cert)
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func remoteLines(profile string) []string {
	var out []string
	for _, ln := range strings.Split(profile, "\n") {
		if strings.HasPrefix(ln, "remote ") || ln == "remote-random" {
			out = append(out, ln)
		}
	}
	return out
}

func TestOVPNMultiRemoteProfile(t *testing.T) {
	s, _, alice, _ := ovpnBatch3Fixture(t)

	baseline := assembleFixtureProfile(t, s, alice)
	if got := remoteLines(baseline); len(got) != 1 || got[0] != "remote jp.example.com 1194" {
		t.Fatalf("baseline remotes = %v", got)
	}

	// Backups configured but the switch off (and remote-random on
	// alone): byte-identical to baseline — the new fields are inert
	// until the inbound opts in.
	setOVPNMultiRemote(t, s, func(p *model.ProtocolSpec) {
		p.OVPNBackupRemotes = []string{"backup1.example.com:1195", "203.0.113.7:1194"}
		p.OVPNRemoteRandom = true
	})
	if got := assembleFixtureProfile(t, s, alice); got != baseline {
		t.Fatalf("switch off changed the profile:\n%s\n--- want:\n%s", got, baseline)
	}

	// On: primary first, backups in configured order, no
	// remote-random unless its own switch is on.
	setOVPNMultiRemote(t, s, func(p *model.ProtocolSpec) {
		p.OVPNMultiRemote = true
		p.OVPNRemoteRandom = false
	})
	on := assembleFixtureProfile(t, s, alice)
	want := []string{"remote jp.example.com 1194", "remote backup1.example.com 1195", "remote 203.0.113.7 1194"}
	if got := remoteLines(on); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("multi-remote lines = %v, want %v", got, want)
	}
	// Nothing else in the profile changed: stripping the two added
	// remote lines reproduces the baseline byte for byte.
	stripped := strings.Replace(on, "remote backup1.example.com 1195\nremote 203.0.113.7 1194\n", "", 1)
	if stripped != baseline {
		t.Fatalf("enabled profile differs beyond the remote lines:\n%s\n--- want:\n%s", stripped, baseline)
	}

	// remote-random on: exactly one such line, after the remotes.
	setOVPNMultiRemote(t, s, func(p *model.ProtocolSpec) { p.OVPNRemoteRandom = true })
	rnd := assembleFixtureProfile(t, s, alice)
	want = append(want, "remote-random")
	if got := remoteLines(rnd); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("remote-random lines = %v, want %v", got, want)
	}
}

func TestOVPNMultiRemoteEntryPoints(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	setOVPNMultiRemote(t, s, func(p *model.ProtocolSpec) {
		p.OVPNMultiRemote = true
		p.OVPNBackupRemotes = []string{"backup1.example.com:1195"}
	})

	// Portal (user centre) download.
	c := portalGameClient(t, base, s, alice)
	code, profile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK || !strings.Contains(profile, "remote backup1.example.com 1195\n") {
		t.Fatalf("portal profile: %d\n%s", code, profile)
	}

	// Admin export path (vpnExportFor → assembleOVPN).
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", "n1").Error; err != nil {
		t.Fatal(err)
	}
	file, err := s.vpnExportFor(&in, &node, alice, vpnexport.FormatOVPN)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(file.Body, "remote jp.example.com 1194\nremote backup1.example.com 1195\n") {
		t.Fatalf("admin export profile missing ordered remotes:\n%s", file.Body)
	}
}

func TestOVPNBackupRemoteValidation(t *testing.T) {
	valid := [][]string{
		nil,
		{"backup.example.com:1194"},
		{"203.0.113.7:1195"},
		{"[2001:db8::1]:8443"},
		{"a:1", "host-name.internal:65535"},
	}
	for _, tc := range valid {
		if err := validateOVPNBackupRemotes(tc); err != nil {
			t.Fatalf("valid %v rejected: %v", tc, err)
		}
	}
	invalid := [][]string{
		{"noport"},
		{"host:"},
		{":1194"},
		{"host:0"},
		{"host:65536"},
		{"host:abc"},
		{"bad host:1194"},
		{"-bad-.example.com:1194"},
		{"http://example.com:1194"},
		{"exa mple.com:1194"},
	}
	for _, tc := range invalid {
		if err := validateOVPNBackupRemotes(tc); err == nil {
			t.Fatalf("invalid %v accepted", tc)
		}
	}
	tooMany := make([]string, maxOVPNBackupRemotes+1)
	for i := range tooMany {
		tooMany[i] = "backup.example.com:1194"
	}
	if err := validateOVPNBackupRemotes(tooMany); err == nil {
		t.Fatal("over-cap list accepted")
	}
}

func TestOVPNBackupRemoteRejectedAtSave(t *testing.T) {
	_, c, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	code, out := c.do("POST", "/inbounds", map[string]any{
		"nodeId": "n1", "core": "openvpn", "tag": "ovpn-bad", "port": 1195,
		"protocol": map[string]any{
			"type": "openvpn", "vpnPoolV4": "10.12.0.0/24",
			"ovpnMultiRemote": true, "ovpnBackupRemotes": []string{"bad host:1194"},
		},
	})
	if code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "备用入口") {
		t.Fatalf("bad backup entry at save: %d %v, want 400 naming the entry", code, out)
	}
}
