package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Group networking validation (batch A1): syntax, self-overlap,
// pool overlap and cross-user overlap are all rejected; a clean
// config passes.
func TestValidateOVPNClientNet(t *testing.T) {
	pool := "10.11.0.0/24"
	cases := []struct {
		name                         string
		subnets, routes, dns, others []string
		wantErr                      string
	}{
		{"clean", []string{"192.168.1.0/24"}, []string{"10.20.0.0/16"}, []string{"192.168.1.1"}, nil, ""},
		{"empty ok", nil, nil, nil, nil, ""},
		{"bad subnet cidr", []string{"192.168.1.0/33"}, nil, nil, nil, "不是合法的 IPv4 CIDR"},
		{"subnet not cidr", []string{"192.168.1.1"}, nil, nil, nil, "不是合法的 IPv4 CIDR"},
		{"ipv6 subnet", []string{"fd00::/64"}, nil, nil, nil, "不是合法的 IPv4 CIDR"},
		{"bad route", nil, []string{"10.0.0.0/x"}, nil, nil, "不是合法的 IPv4 CIDR"},
		{"bad dns", nil, nil, []string{"dns.example.com"}, nil, "不是合法的 IPv4 地址"},
		{"pool overlap", []string{"10.11.0.0/25"}, nil, nil, nil, "与入站地址池"},
		{"pool contains", []string{"10.0.0.0/8"}, nil, nil, nil, "与入站地址池"},
		{"self overlap", []string{"192.168.1.0/24", "192.168.1.128/25"}, nil, nil, nil, "互相重叠"},
		{"duplicate", []string{"192.168.1.0/24", "192.168.1.0/24"}, nil, nil, nil, "互相重叠"},
		{"other user overlap", []string{"192.168.1.0/25"}, nil, nil, []string{"192.168.1.0/24"}, "其他用户已宣告"},
		{"adjacent ok", []string{"192.168.2.0/24"}, nil, nil, []string{"192.168.1.0/24"}, ""},
	}
	for _, tc := range cases {
		err := validateOVPNClientNet(pool, tc.subnets, tc.routes, tc.dns, tc.others)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: err=%v, want nil", tc.name, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err=%v, want containing %q", tc.name, err, tc.wantErr)
		}
	}
}

// End to end at panel level: PUT writes the config, GET reads it
// back, the spec carries it onto the served user, another user's
// overlapping announcement is refused, and a config-only row does
// not break later static-IP allocation.
func TestOVPNClientNetAPIAndSpec(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})

	put := func(uid string, body map[string]any) (int, map[string]any) {
		return c.do("PUT", "/users/"+uid+"/ovpn-client-net", body)
	}
	code, out := put(aliceID, map[string]any{
		"inboundId":  "o1",
		"subnets":    []string{"192.168.1.0/24"},
		"pushRoutes": []string{"10.20.0.0/16"},
		"pushDns":    []string{"192.168.1.1"},
	})
	if code != 200 {
		t.Fatalf("put alice net: %d %v", code, out)
	}
	code, out = c.do("GET", "/users/"+aliceID+"/ovpn-client-net", nil)
	if code != 200 {
		t.Fatalf("get alice net: %d %v", code, out)
	}
	list, _ := out["ovpnClientNet"].([]any)
	if len(list) != 1 {
		t.Fatalf("configs = %v, want 1", out)
	}
	row, _ := list[0].(map[string]any)
	if row["inboundId"] != "o1" || row["inboundTag"] != "ovpn-jp" {
		t.Fatalf("row identity wrong: %v", row)
	}
	if subs, _ := row["subnets"].([]any); len(subs) != 1 || subs[0] != "192.168.1.0/24" {
		t.Fatalf("subnets = %v", row["subnets"])
	}

	// Invalid CIDR and pool overlap are refused on write.
	if code, out := put(aliceID, map[string]any{"inboundId": "o1", "subnets": []string{"10.11.0.0/25"}}); code == 200 {
		t.Fatalf("pool-overlapping subnet accepted: %v", out)
	}
	if code, out := put(aliceID, map[string]any{"inboundId": "o1", "subnets": []string{"bogus"}}); code == 200 {
		t.Fatalf("invalid CIDR accepted: %v", out)
	}

	// Bob: an overlapping announcement is refused, a disjoint one ok.
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)
	if code, out := put(bobID, map[string]any{"inboundId": "o1", "subnets": []string{"192.168.1.128/25"}}); code == 200 {
		t.Fatalf("cross-user overlapping subnet accepted: %v", out)
	}
	if code, out := put(bobID, map[string]any{"inboundId": "o1", "subnets": []string{"192.168.9.0/24"}}); code != 200 {
		t.Fatalf("put bob net: %d %v", code, out)
	}

	// Issue alice's cert: the spec must carry her net config.
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	in := specInbound(t, s, "o1")
	if len(in.Users) != 1 {
		t.Fatalf("spec users = %+v", in.Users)
	}
	u := in.Users[0]
	if len(u.OVPNSubnets) != 1 || u.OVPNSubnets[0] != "192.168.1.0/24" ||
		len(u.OVPNPushRoutes) != 1 || u.OVPNPushRoutes[0] != "10.20.0.0/16" ||
		len(u.OVPNPushDNS) != 1 || u.OVPNPushDNS[0] != "192.168.1.1" {
		t.Fatalf("spec user net config = %+v", u)
	}

	// Enable static IPs: alice's config-only row must be allocated
	// an address in place, keeping her subnets.
	var inb store.Inbound
	if err := s.st.DB.First(&inb, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&inb)
	m.Protocol.OVPNStaticIP = true
	inb.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&inb).Error; err != nil {
		t.Fatal(err)
	}
	in = specInbound(t, s, "o1")
	u = in.Users[0]
	if u.VPNStaticIP != "10.11.0.2" {
		t.Fatalf("static ip = %q, want 10.11.0.2", u.VPNStaticIP)
	}
	if len(u.OVPNSubnets) != 1 || u.OVPNSubnets[0] != "192.168.1.0/24" {
		t.Fatalf("subnets lost after allocation: %+v", u)
	}
}
