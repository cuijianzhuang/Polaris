package panel

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// WireGuard mesh batch 3 (design wireguard-mesh §4.2/§4.3/§7):
// the subnet-announcement write surface (admin API + portal
// self-service, one shared validation) and graded group rules
// (save-time member existence + spec group resolution).

func TestWGClientNetAdminAPI(t *testing.T) {
	s, _, c, aliceID, _ := wgBatch1Fixture(t)
	put := func(userID string, body map[string]any) (int, map[string]any) {
		return c.do("PUT", "/users/"+userID+"/wg-client-net", body)
	}
	// Happy path: alice announces her home LAN on w1.
	code, out := put(aliceID, map[string]any{
		"inboundId": "w1", "deviceId": "", "subnets": []string{"192.168.7.0/24"},
	})
	if code != 200 {
		t.Fatalf("put: %d %v", code, out)
	}
	rows := out["wgClientNet"].([]any)
	if len(rows) != 1 {
		t.Fatalf("views = %v, want one row", out)
	}
	row := rows[0].(map[string]any)
	if row["inboundTag"] != "wg-jp" || row["deviceId"] != "" ||
		len(row["subnets"].([]any)) != 1 || row["subnets"].([]any)[0] != "192.168.7.0/24" {
		t.Fatalf("view row wrong: %v", row)
	}
	// GET reports the same state.
	code, out = c.do("GET", "/users/"+aliceID+"/wg-client-net", nil)
	if code != 200 || len(out["wgClientNet"].([]any)) != 1 {
		t.Fatalf("get: %d %v", code, out)
	}
	// Validation: bad CIDR, pool overlap, self-overlap.
	for name, subs := range map[string][]string{
		"bad cidr":      {"192.168.7.0/33"},
		"pool overlap":  {"10.13.0.128/25"},
		"self overlap":  {"192.168.9.0/24", "192.168.9.128/25"},
		"ipv6 rejected": {"fd00::/64"},
	} {
		if code, out := put(aliceID, map[string]any{
			"inboundId": "w1", "deviceId": "", "subnets": subs,
		}); code != 400 {
			t.Fatalf("%s: %d %v, want 400", name, code, out)
		}
	}
	// Cross-user overlap: bob cannot announce alice's LAN.
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)
	if code, out := put(bobID, map[string]any{
		"inboundId": "w1", "deviceId": "", "subnets": []string{"192.168.7.128/25"},
	}); code != 400 {
		t.Fatalf("cross-user overlap: %d %v, want 400", code, out)
	}
	// Same user, other device: still an overlap (per-device check).
	if code, out := put(aliceID, map[string]any{
		"inboundId": "w1", "deviceId": "abcd1234", "subnets": []string{"192.168.7.0/25"},
	}); code != 400 {
		t.Fatalf("cross-device overlap: %d %v, want 400", code, out)
	}
	// A disjoint subnet for the second device is fine.
	if code, out := put(aliceID, map[string]any{
		"inboundId": "w1", "deviceId": "abcd1234", "subnets": []string{"192.168.8.0/24"},
	}); code != 200 {
		t.Fatalf("second device disjoint: %d %v", code, out)
	}
	// The announcement reaches the spec (peer AllowedIPs material)
	// and the mesh-mode .conf once the device holds a key.
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{}); code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	in := specInbound(t, s, "w1")
	if in == nil || len(in.Users) != 1 {
		t.Fatalf("spec = %+v, want alice's device only", in)
	}
	if got := in.Users[0].WGSubnets; len(got) != 1 || got[0] != "192.168.7.0/24" {
		t.Fatalf("spec subnets = %v, want [192.168.7.0/24]", got)
	}
	code2, conf := wgAdminRaw(t, c, "/wireguard/peers/download?userId="+aliceID+"&inboundId=w1&deviceId=")
	if code2 != 200 || !strings.Contains(conf, "192.168.7.0/24") {
		t.Fatalf("conf download: %d, mesh AllowedIPs must carry the announcement:\n%s", code2, conf)
	}
	// Clearing withdraws the announcement.
	if code, _ := put(aliceID, map[string]any{
		"inboundId": "w1", "deviceId": "", "subnets": []string{},
	}); code != 200 {
		t.Fatalf("clear: %d", code)
	}
	code, out = c.do("GET", "/users/"+aliceID+"/wg-client-net", nil)
	if code != 200 {
		t.Fatalf("get after clear: %d %v", code, out)
	}
	for _, r := range out["wgClientNet"].([]any) {
		m := r.(map[string]any)
		if m["deviceId"] == "" && len(m["subnets"].([]any)) != 0 {
			t.Fatalf("default device announcement must be gone after clearing: %v", out)
		}
	}
}

func TestWGGroupPrepareAndSpec(t *testing.T) {
	s, c, aliceID, _, _ := wgFixture(t, []string{model.VPNWireGuardFeature})
	wgKeyFor(t, s, aliceID, "")
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)
	wgKeyFor(t, s, bobID, "")

	// prepareInbound refuses a group naming a nonexistent user…
	mk := func(members []string) *model.Inbound {
		return &model.Inbound{
			ID: "w9", NodeID: "n1", Tag: "wg-x", Core: model.CoreWireGuard, Port: 51829,
			Protocol: model.ProtocolSpec{
				Type: model.ProtoWireGuard, VPNPoolV4: "10.19.0.0/24",
				WGGroupRules: &model.WGGroupRules{Groups: []model.WGGroup{{Name: "home", Members: members}}},
			},
		}
	}
	if err := s.prepareInbound(mk([]string{"no-such-user"})); err == nil {
		t.Fatal("prepareInbound must reject a group with a nonexistent member")
	}
	// …and accepts real ones.
	if err := s.prepareInbound(mk([]string{aliceID})); err != nil {
		t.Fatalf("prepareInbound with a real member: %v", err)
	}

	// Spec resolution: alice lands in "home", bob stays ungrouped.
	row := mustInbound(t, s, "w1")
	proto := row.Protocol.V
	proto.WGGroupRules = &model.WGGroupRules{Groups: []model.WGGroup{
		{Name: "home", Members: []string{aliceID}},
	}}
	if err := s.st.DB.Model(&store.Inbound{}).Where("id = ?", "w1").
		Update("protocol", store.NewJSON(proto)).Error; err != nil {
		t.Fatal(err)
	}
	in := specInbound(t, s, "w1")
	if in == nil || len(in.Users) != 2 {
		t.Fatalf("spec = %+v, want both devices", in)
	}
	byUser := map[string]model.User{}
	for _, u := range in.Users {
		byUser[u.ID] = u
	}
	if got := byUser[aliceID].WGGroup; got != "home" {
		t.Fatalf("alice spec group = %q, want home", got)
	}
	if got := byUser[bobID].WGGroup; got != "" {
		t.Fatalf("bob spec group = %q, want ungrouped", got)
	}
}

func TestWGPortalSubnetsEndpoint(t *testing.T) {
	s, base, alice := wgPortalFixture(t)
	c := portalGameClient(t, base, s, alice)

	// Download once so the default device exists (auto-issue),
	// then the page carries its per-inbound networking block.
	if code, _ := c.req("GET", "/u/vpn/wg/w1", nil, false); code != http.StatusOK {
		t.Fatalf("download: %d", code)
	}
	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "wg-net-edit") || !strings.Contains(page, "未启用分级") {
		t.Fatalf("page must carry the networking block with group state: %d", code)
	}
	// Save an announcement for the default device on w1.
	code, body := c.req("POST", "/u/vpn/wg/devices/subnets", map[string]any{
		"deviceId": "", "inboundId": "w1", "subnets": []string{"192.168.9.0/24"},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("save subnets: %d %s", code, body)
	}
	var row store.WGStaticIP
	if err := s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?", alice.ID, "", "w1").Error; err != nil {
		t.Fatal(err)
	}
	if got := wgSubnetList(row); len(got) != 1 || got[0] != "192.168.9.0/24" {
		t.Fatalf("stored subnets = %v", got)
	}
	// Bob's fixture announcement (192.168.7.0/24 on w1) fences
	// alice out of that range; the pool is fenced too.
	for name, subs := range map[string][]string{
		"overlap bob":  {"192.168.7.128/25"},
		"overlap pool": {"10.13.0.0/25"},
		"bad cidr":     {"10.0.0.0/33"},
	} {
		if code, body := c.req("POST", "/u/vpn/wg/devices/subnets", map[string]any{
			"deviceId": "", "inboundId": "w1", "subnets": subs,
		}, true); code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s, want 400", name, code, body)
		}
	}
	// An inbound alice is not entitled to is refused (w2 exists but
	// the fixture grants both users both inbounds via the node —
	// use a made-up inbound instead).
	if code, _ := c.req("POST", "/u/vpn/wg/devices/subnets", map[string]any{
		"deviceId": "", "inboundId": "nope", "subnets": []string{"192.168.10.0/24"},
	}, true); code != http.StatusNotFound {
		t.Fatalf("unknown inbound: %d, want 404", code)
	}
	// The saved announcement shows on the page.
	code, page = c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "192.168.9.0/24") {
		t.Fatalf("page must show the saved announcement: %d", code)
	}
}
