package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core/coretest"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// TUIC game carriage (protocol expansion batch 1, design §11): the
// shadow identity lands on a TUIC game inbound for traffic users,
// while time users stay fail-closed — TUIC has no session source, so
// even a node advertising game-time-v1 must not receive them. The
// client config carries a tuic outbound with the user's UUID and the
// derived game credential as its password half.

const (
	tuicTrafficUUID = "10000000-0000-4000-8000-0000000000a1"
	tuicTimeUUID    = "10000000-0000-4000-8000-0000000000a2"
)

func gameTUICFixture(t *testing.T, s *Server) {
	t.Helper()
	db := s.st.DB
	// The node advertises game-time-v1 on purpose: the TUIC protocol
	// gate, not the feature flag, is what must keep time users out.
	db.Create(&store.Node{ID: "n1", Name: "tokyo", Address: "203.0.113.9", Status: "online", Region: "JP", Flag: "🇯🇵",
		AgentFeatures: store.NewJSON([]string{model.GameTimeFeature})})
	db.Create(&store.Inbound{ID: "t-in", NodeID: "n1", Core: model.CoreSingbox, Tag: "game-tuic", Port: 24444, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoTUIC, CongestionControl: "bbr"}),
		Transport: store.NewJSON(model.TransportSpec{Type: model.TransQUIC}),
		Security:  store.NewJSON(coretest.TLS(t, "game.example.com"))})
	db.Create(&store.Inbound{ID: "ss-in", NodeID: "n1", Core: model.CoreSingbox, Tag: "game-ss", Port: 24445, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoShadowsocks, Method: "2022-blake3-aes-128-gcm"})})

	traffic := store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 2,
		GameServices: store.NewJSON([]string{"pubg-krjp"}), GameTraffic: 200 << 30}
	users := []*store.User{
		{ID: "u-tuic-traffic", Username: "u-tuic-traffic", UUID: tuicTrafficUUID, Password: "pw1", SubToken: "subtok-tuic-traffic-01",
			GameToken: "gametok-tuic-traffic-01", GameSource: "grant", GameEntitlement: traffic},
		{ID: "u-tuic-time", Username: "u-tuic-time", UUID: tuicTimeUUID, Password: "pw2", SubToken: "subtok-tuic-time-000002",
			GameToken: "gametok-tuic-time-000002", GameSource: "grant",
			GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameTimeLimitSec: 100 * 3600}},
	}
	for _, u := range users {
		mkGameUser(t, s, u)
	}
}

func enableTUICGameRole(t *testing.T, s *Server) {
	t.Helper()
	s.st.SetSetting("game_accel_enabled", "true")
	row := &store.NodeGame{NodeID: "n1", Enabled: true, LineType: "iplc", InboundID: "t-in",
		Services: store.NewJSON([]string{"pubg-krjp"})}
	if err := s.st.DB.Create(row).Error; err != nil {
		t.Fatal(err)
	}
}

func TestGameTUICSpecDelivery(t *testing.T) {
	s := newTestServer(t)
	gameTUICFixture(t, s)
	enableTUICGameRole(t, s)

	users := specInboundUsers(t, s, "t-in")
	if got := specUserIDs(users); !slices.Equal(got, []string{"u-tuic-traffic#game"}) {
		t.Fatalf("tuic game inbound users %v, want only the traffic shadow (time user fail-closed)", got)
	}
	shadow := users[0]
	if shadow.UUID != tuicTrafficUUID {
		t.Fatalf("shadow uuid %q, want the owner's %q (TUIC authenticates uuid + password)", shadow.UUID, tuicTrafficUUID)
	}
	if want := gameCredential(s.cfg.SecretKey, "u-tuic-traffic", 0); shadow.Password != want {
		t.Fatalf("shadow password %q, want derived game credential %q", shadow.Password, want)
	}

	// The time user sees no reachable node either, despite the
	// game-time-v1 advertisement.
	var timeUser store.User
	s.st.DB.First(&timeUser, "id = ?", "u-tuic-time")
	if reach, err := s.gameReachableNodes(&timeUser); err != nil || len(reach) != 0 {
		t.Fatalf("time user reach = %v, %v; want none on a TUIC node", reach, err)
	}
	var trafficUser store.User
	s.st.DB.First(&trafficUser, "id = ?", "u-tuic-traffic")
	if reach, err := s.gameReachableNodes(&trafficUser); err != nil || len(reach) != 1 {
		t.Fatalf("traffic user reach = %v, %v; want the TUIC node", reach, err)
	}
}

func TestGameTUICRoleAPI(t *testing.T) {
	s, _, c := newAdminClient(t)
	gameTUICFixture(t, s)

	put := func(inboundID string) (int, map[string]any) {
		return c.do("PUT", "/nodes/n1/game", map[string]any{"enabled": true, "inboundId": inboundID})
	}
	if code, out := put("t-in"); code != 200 {
		t.Fatalf("tuic game inbound rejected: %d %v", code, out)
	}
	// Batch 1 boundary: shadowsocks joins the set only in batch 2.
	if code, out := put("ss-in"); code != 400 {
		t.Fatalf("shadowsocks inbound accepted before its batch: %d %v", code, out)
	}
}

func TestGameTUICSubscriptionConfig(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	gameTUICFixture(t, s)
	enableTUICGameRole(t, s)

	code, cfg, raw := getGameConfig(t, srv.URL, "gametok-tuic-traffic-01", "singbox")
	if code != 200 {
		t.Fatalf("traffic user: %d %s", code, raw)
	}
	if got := selectorMembers(t, cfg); !slices.Equal(got, []string{"tokyo"}) {
		t.Fatalf("selector members %v", got)
	}
	var tuic map[string]any
	for _, r := range cfg["outbounds"].([]any) {
		if o := r.(map[string]any); o["type"] == "tuic" {
			tuic = o
		}
	}
	if tuic == nil {
		t.Fatalf("no tuic outbound in game config: %s", raw)
	}
	if tuic["uuid"] != tuicTrafficUUID {
		t.Fatalf("tuic uuid %v, want %s", tuic["uuid"], tuicTrafficUUID)
	}
	if want := gameCredential(s.cfg.SecretKey, "u-tuic-traffic", 0); tuic["password"] != want {
		t.Fatalf("tuic password %v, want derived game credential %v", tuic["password"], want)
	}

	// The time user gets the no-nodes reason placeholder, not a config
	// pointing at a node that cannot meter their sessions.
	code, cfg, raw = getGameConfig(t, srv.URL, "gametok-tuic-time-000002", "singbox")
	if code != 200 || !strings.Contains(raw, "暂无可用的游戏节点") {
		t.Fatalf("time user: %d %s", code, raw)
	}
	if got := selectorMembers(t, cfg); len(got) == 1 && got[0] == "tokyo" {
		t.Fatalf("time user was served the TUIC node: %v", got)
	}

	// When a sing-box binary is available, the generated client
	// config must pass its own checker (same gate as CI).
	bin := os.Getenv("POLARIS_SINGBOX_BIN")
	if bin == "" {
		t.Skip("POLARIS_SINGBOX_BIN not set")
	}
	_, _, raw = getGameConfig(t, srv.URL, "gametok-tuic-traffic-01", "singbox")
	path := filepath.Join(t.TempDir(), "game.json")
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "check", "-c", path).CombinedOutput(); err != nil {
		t.Fatalf("sing-box check rejected the TUIC game config: %v\n%s", err, out)
	}
}
