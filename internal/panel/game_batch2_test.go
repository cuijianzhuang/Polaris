package panel

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// Batch 2 fixtures: one node with a normal VLESS inbound and a
// Hysteria2 game inbound, a group granting the plain user both, and a
// spread of game users (traffic / time / capped / game-expired /
// none). The game role row is created separately by each test.
func gameBatch2Fixture(t *testing.T, s *Server) {
	t.Helper()
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "tokyo", Address: "203.0.113.9", Status: "online", Region: "JP", Flag: "🇯🇵"})
	db.Create(&store.Inbound{ID: "n-in", NodeID: "n1", Core: model.CoreXray, Tag: "normal", Port: 443, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoVLESS})})
	db.Create(&store.Inbound{ID: "g-in", NodeID: "n1", Core: model.CoreHysteria, Tag: "game", Port: 24443, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoHysteria2})})
	db.Create(&store.Group{ID: "g1", Name: "g1"})
	db.Create(&store.GroupInbound{GroupID: "g1", InboundID: "n-in"})
	db.Create(&store.GroupInbound{GroupID: "g1", InboundID: "g-in"})
	plain := &store.User{ID: "plain", Username: "plain", UUID: "uuid-plain", Password: "pw-plain", SubToken: "subtok-plain-00000001"}
	mkGameUser(t, s, plain)
	db.Create(&store.UserGroup{UserID: "plain", GroupID: "g1"})

	traffic := store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 2,
		GameServices: store.NewJSON([]string{"pubg-krjp"}), GameTraffic: 200 << 30}
	users := []*store.User{
		{ID: "u-traffic", Username: "u-traffic", UUID: "uuid-u-traffic", Password: "pw1", SubToken: "subtok-traffic-000001",
			GameToken: "gametok-traffic-00000001", GameEntitlement: traffic, GameSource: "grant"},
		{ID: "u-traffic-all", Username: "u-traffic-all", UUID: "uuid-u-traffic-all", Password: "pw2", SubToken: "subtok-traffic-000002",
			GameToken: "gametok-traffic-00000002", GameSource: "grant",
			GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameTraffic: 200 << 30}},
		{ID: "u-time", Username: "u-time", UUID: "uuid-u-time", Password: "pw3", SubToken: "subtok-time-0000000003",
			GameToken: "gametok-time-00000000003", GameSource: "grant",
			GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameTimeLimitSec: 100 * 3600}},
		{ID: "u-capped", Username: "u-capped", UUID: "uuid-u-capped", Password: "pw4", SubToken: "subtok-capped-00000004",
			GameToken: "gametok-capped-00000004", GameSource: "grant", GameUsed: 200 << 30,
			GameEntitlement: traffic},
		{ID: "u-none", Username: "u-none", UUID: "uuid-u-none", Password: "pw5", SubToken: "subtok-none-0000000005",
			GameToken: "gametok-none-00000000005"},
	}
	for _, u := range users {
		mkGameUser(t, s, u)
	}
	past := time.Now().UTC().Add(-time.Hour)
	u := &store.User{ID: "u-gamexp", Username: "u-gamexp", UUID: "uuid-u-gamexp", Password: "pw6", SubToken: "subtok-gamexp-00000006",
		GameToken: "gametok-gamexp-00000006", GameSource: "grant", GameExpireAt: &past,
		GameEntitlement: traffic}
	mkGameUser(t, s, u)
}

func enableGameRole(t *testing.T, s *Server, services ...string) {
	t.Helper()
	s.st.SetSetting("game_accel_enabled", "true")
	row := &store.NodeGame{NodeID: "n1", Enabled: true, LineType: "iplc", InboundID: "g-in",
		Services: store.NewJSON(services)}
	if err := s.st.DB.Create(row).Error; err != nil {
		t.Fatal(err)
	}
}

func specInboundUsers(t *testing.T, s *Server, inboundID string) []model.User {
	t.Helper()
	spec, err := s.BuildSpec("n1")
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range spec.Inbounds {
		if in.ID == inboundID {
			return in.Users
		}
	}
	t.Fatalf("inbound %s not in spec", inboundID)
	return nil
}

func specUserIDs(us []model.User) []string {
	out := []string{}
	for _, u := range us {
		out = append(out, u.ID)
	}
	return out
}

// Traffic-mode shadows land on the game inbound with the derived
// credential; time-mode (fail-closed), capped, game-expired and
// unentitled users do not; grant users and shares never leak onto the
// game inbound; the normal inbound keeps exactly its grant users.
func TestGameSpecDelivery(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-krjp")

	game := specInboundUsers(t, s, "g-in")
	if got := specUserIDs(game); !slices.Equal(got, []string{"u-traffic#game", "u-traffic-all#game"}) {
		t.Fatalf("game inbound users %v", got)
	}
	for _, u := range game {
		main := mainIdentity(u.ID)
		var owner store.User
		s.st.DB.First(&owner, "id = ?", main)
		want := gameCredential(s.cfg.SecretKey, main, owner.GameCredentialVersion)
		if u.Password != want {
			t.Fatalf("%s password %q, want derived %q", u.ID, u.Password, want)
		}
	}
	if got := specUserIDs(specInboundUsers(t, s, "n-in")); !slices.Equal(got, []string{"plain"}) {
		t.Fatalf("normal inbound users %v, want [plain]", got)
	}
}

// With the master switch off the game inbound falls back to its
// ordinary grant-based user set, and the normal inbound's user set is
// byte-identical whether the game feature is on or off (regression).
func TestGameSpecMasterSwitchOffAndRegression(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)

	offJSON, _ := json.Marshal(specInboundUsers(t, s, "n-in"))
	if got := specUserIDs(specInboundUsers(t, s, "g-in")); !slices.Equal(got, []string{"plain"}) {
		t.Fatalf("feature off: game inbound users %v, want grant fallback [plain]", got)
	}
	enableGameRole(t, s, "pubg-krjp")
	onJSON, _ := json.Marshal(specInboundUsers(t, s, "n-in"))
	if string(offJSON) != string(onJSON) {
		t.Fatalf("normal inbound users changed by the game feature:\noff %s\non  %s", offJSON, onJSON)
	}
	s.st.SetSetting("game_accel_enabled", "false")
	if got := specUserIDs(specInboundUsers(t, s, "g-in")); !slices.Equal(got, []string{"plain"}) {
		t.Fatalf("switch off: game inbound users %v, want grant fallback [plain]", got)
	}
}

// A disabled role row, and a role whose services do not intersect the
// entitlement's, both serve no shadow for that user.
func TestGameSpecRoleDisabledAndCoverage(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-as") // node serves AS only
	game := specInboundUsers(t, s, "g-in")
	if got := specUserIDs(game); !slices.Equal(got, []string{"u-traffic-all#game"}) {
		t.Fatalf("coverage: game inbound users %v, want only the unrestricted user", got)
	}
	s.st.DB.Model(&store.NodeGame{}).Where("node_id = ?", "n1").Update("disabled", true)
	if got := specUserIDs(specInboundUsers(t, s, "g-in")); !slices.Equal(got, []string{"plain"}) {
		t.Fatalf("disabled role: game inbound users %v, want grant fallback [plain]", got)
	}
}

// Rotating the game credential (token reset) changes the password the
// next spec carries, so configs downloaded earlier stop working.
func TestGameSpecCredentialRotation(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-krjp")

	before := specInboundUsers(t, s, "g-in")
	var pw1 string
	for _, u := range before {
		if u.ID == "u-traffic#game" {
			pw1 = u.Password
		}
	}
	if pw1 == "" {
		t.Fatal("shadow not served before rotation")
	}
	var user store.User
	s.st.DB.First(&user, "id = ?", "u-traffic")
	if err := s.resetGameToken(&user); err != nil {
		t.Fatal(err)
	}
	after := specInboundUsers(t, s, "g-in")
	var pw2 string
	for _, u := range after {
		if u.ID == "u-traffic#game" {
			pw2 = u.Password
		}
	}
	want := gameCredential(s.cfg.SecretKey, "u-traffic", 1)
	if pw2 != want || pw2 == pw1 {
		t.Fatalf("after rotation password %q, want new derived %q (was %q)", pw2, want, pw1)
	}
}

// The node role API validates the D1 preconditions loudly: offline
// node, missing / foreign / non-Hysteria2 / disabled inbound, unknown
// service key, unknown line type.
func TestGameNodeRoleAPI(t *testing.T) {
	s, _, c := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "tokyo", Address: "203.0.113.9", Status: "online", Region: "JP"})
	db.Create(&store.Node{ID: "n2", Name: "osaka", Address: "203.0.113.10", Status: "offline"})
	db.Create(&store.Inbound{ID: "g-in", NodeID: "n1", Core: model.CoreHysteria, Tag: "game", Port: 24443, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoHysteria2})})
	db.Create(&store.Inbound{ID: "v-in", NodeID: "n1", Core: model.CoreXray, Tag: "vless", Port: 443, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoVLESS})})
	db.Create(&store.Inbound{ID: "off-in", NodeID: "n1", Core: model.CoreHysteria, Tag: "off", Port: 24444, Enabled: false,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoHysteria2})})

	put := func(nodeID string, body map[string]any) (int, map[string]any) {
		return c.do("PUT", "/nodes/"+nodeID+"/game", body)
	}
	if code, out := put("n2", map[string]any{"enabled": true, "inboundId": "g-in"}); code != 400 {
		t.Fatalf("offline node accepted: %d %v", code, out)
	}
	if code, out := put("n1", map[string]any{"enabled": true, "inboundId": "nope"}); code != 400 {
		t.Fatalf("missing inbound accepted: %d %v", code, out)
	}
	if code, out := put("n1", map[string]any{"enabled": true, "inboundId": "v-in"}); code != 400 {
		t.Fatalf("non-hy2 inbound accepted: %d %v", code, out)
	}
	if code, out := put("n1", map[string]any{"enabled": true, "inboundId": "off-in"}); code != 400 {
		t.Fatalf("disabled inbound accepted: %d %v", code, out)
	}
	if code, out := put("n1", map[string]any{"enabled": true, "inboundId": "g-in", "services": []string{"nope"}}); code != 400 {
		t.Fatalf("unknown service accepted: %d %v", code, out)
	}
	if code, out := put("n1", map[string]any{"enabled": true, "inboundId": "g-in", "lineType": "magic"}); code != 400 {
		t.Fatalf("unknown line type accepted: %d %v", code, out)
	}
	code, out := put("n1", map[string]any{"enabled": true, "inboundId": "g-in", "lineType": "iplc", "services": []string{"pubg-krjp"}})
	if code != 200 {
		t.Fatalf("valid role rejected: %d %v", code, out)
	}
	code, out = c.do("GET", "/nodes/n1/game", nil)
	if code != 200 || out["enabled"] != true || out["inboundId"] != "g-in" || out["lineType"] != "iplc" {
		t.Fatalf("GET view %d %v", code, out)
	}
	if _, ok := out["catalog"]; !ok {
		t.Fatal("GET view lacks the service catalog")
	}
}

func getGameConfig(t *testing.T, base, token, format string) (int, map[string]any, string) {
	t.Helper()
	url := base + "/sub/game/" + token
	if format != "" {
		url += "?format=" + format
	}
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var cfg map[string]any
	_ = json.Unmarshal(body, &cfg)
	return resp.StatusCode, cfg, string(body)
}

func selectorMembers(t *testing.T, cfg map[string]any) []string {
	t.Helper()
	for _, raw := range cfg["outbounds"].([]any) {
		if o := raw.(map[string]any); o["tag"] == sub.GameSelectorTag {
			var out []string
			for _, m := range o["outbounds"].([]any) {
				out = append(out, m.(string))
			}
			return out
		}
	}
	t.Fatal("selector not found")
	return nil
}

// The config endpoint renders a TUN config for a served traffic user
// and reason placeholders for everyone else.
func TestGameSubscriptionEndpoint(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-krjp")

	code, cfg, _ := getGameConfig(t, srv.URL, "gametok-traffic-00000001", "singbox")
	if code != 200 {
		t.Fatalf("traffic user: %d", code)
	}
	if got := selectorMembers(t, cfg); !slices.Equal(got, []string{"tokyo"}) {
		t.Fatalf("selector members %v", got)
	}
	if final := cfg["route"].(map[string]any)["final"]; final != "direct" {
		t.Fatalf("route final %v", final)
	}
	for _, raw := range cfg["outbounds"].([]any) {
		if o := raw.(map[string]any); o["type"] == "hysteria2" {
			want := gameCredential(s.cfg.SecretKey, "u-traffic", 0)
			if o["password"] != want {
				t.Fatalf("hy2 password %v, want derived %v", o["password"], want)
			}
		}
	}

	reasons := map[string]string{
		"gametok-time-00000000003": "暂无可用的游戏节点", // batch 4: time users are served only on game-time-v1 nodes; this fixture's node advertises none
		"gametok-none-00000000005": "未开通游戏加速",
		"gametok-capped-00000004":  "游戏流量已用完",
		"gametok-gamexp-00000006":  "游戏权益已到期",
		"gametok-traffic-00000002": "", // unrestricted user is served, no reason
	}
	for tok, want := range reasons {
		code, cfg, raw := getGameConfig(t, srv.URL, tok, "")
		if code != 200 {
			t.Fatalf("%s: %d %s", tok, code, raw)
		}
		members := selectorMembers(t, cfg)
		if want == "" {
			if !slices.Equal(members, []string{"tokyo"}) {
				t.Fatalf("%s: members %v, want served", tok, members)
			}
			continue
		}
		if len(members) != 1 || members[0] == "tokyo" {
			t.Fatalf("%s: members %v, want a reason placeholder", tok, members)
		}
		if !json.Valid([]byte(raw)) || !strings.Contains(raw, want) {
			t.Fatalf("%s: config does not carry reason %q: %s", tok, want, raw)
		}
	}

	if code, _, _ := getGameConfig(t, srv.URL, "gametok-traffic-00000001", "clash"); code != 400 {
		t.Fatalf("clash format: %d, want 400", code)
	}
	if code, _, _ := getGameConfig(t, srv.URL, "gametok-unknown-00000000", ""); code != 404 {
		t.Fatalf("unknown token: %d, want 404", code)
	}
}

// With the master switch off the endpoint answers with the
// not-enabled reason instead of nodes.
func TestGameSubscriptionSwitchOff(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	gameBatch2Fixture(t, s)
	s.st.DB.Create(&store.NodeGame{NodeID: "n1", Enabled: true, LineType: "iplc", InboundID: "g-in",
		Services: store.NewJSON([]string{"pubg-krjp"})})
	code, _, raw := getGameConfig(t, srv.URL, "gametok-traffic-00000001", "")
	if code != 200 || !strings.Contains(raw, "游戏加速功能未启用") {
		t.Fatalf("switch off: %d %s", code, raw)
	}
}
