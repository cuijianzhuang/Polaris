package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Shadowsocks game carriage (protocol expansion batch 2, design
// §11): a 2022-cipher SS inbound carries game shadows like any other
// game protocol, but the shadow's SS key must derive from a
// game-scoped seed — the user's own SSSeed rotates only with the main
// credentials, so keying game configs off it would let them survive a
// game-token reset that is documented to kill them. Both sides (spec
// delivery, client config) derive from gameSSSeed, and rotating the
// game credential version rotates the key.

const gameSSServerKey = "Ar9iPjxjvKbx8PmqXbX5Sg==" // 2022-blake3-aes-128-gcm server key

func gameSSFixture(t *testing.T, s *Server) {
	t.Helper()
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "tokyo", Address: "203.0.113.9", Status: "online", Region: "JP", Flag: "🇯🇵"})
	db.Create(&store.Inbound{ID: "ss-in", NodeID: "n1", Core: model.CoreSingbox, Tag: "game-ss", Port: 24446, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoShadowsocks, Method: "2022-blake3-aes-128-gcm", ServerKey: gameSSServerKey})})
	db.Create(&store.Inbound{ID: "ss-legacy", NodeID: "n1", Core: model.CoreSingbox, Tag: "game-ss-legacy", Port: 24447, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoShadowsocks, Method: "aes-256-gcm", ServerKey: "legacy-pw"})})

	traffic := store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 2,
		GameServices: store.NewJSON([]string{"pubg-krjp"}), GameTraffic: 200 << 30}
	u := &store.User{ID: "u-ss-traffic", Username: "u-ss-traffic", UUID: "10000000-0000-4000-8000-0000000000b1",
		Password: "pw1", SSSeed: "owner-seed-must-not-leak-into-game", SubToken: "subtok-ss-traffic-00001",
		GameToken: "gametok-ss-traffic-00001", GameSource: "grant", GameEntitlement: traffic}
	mkGameUser(t, s, u)
}

func enableSSGameRole(t *testing.T, s *Server) {
	t.Helper()
	s.st.SetSetting("game_accel_enabled", "true")
	row := &store.NodeGame{NodeID: "n1", Enabled: true, LineType: "iplc", InboundID: "ss-in",
		Services: store.NewJSON([]string{"pubg-krjp"})}
	if err := s.st.DB.Create(row).Error; err != nil {
		t.Fatal(err)
	}
}

func TestGameSSRoleAPI(t *testing.T) {
	s, _, c := newAdminClient(t)
	gameSSFixture(t, s)

	put := func(inboundID string) (int, map[string]any) {
		return c.do("PUT", "/nodes/n1/game", map[string]any{"enabled": true, "inboundId": inboundID})
	}
	if code, out := put("ss-in"); code != 200 {
		t.Fatalf("ss 2022 game inbound rejected: %d %v", code, out)
	}
	if code, out := put("ss-legacy"); code != 400 {
		t.Fatalf("legacy-cipher ss inbound accepted as game inbound: %d %v", code, out)
	}
}

func TestGameSSSpecDeliveryAndRotation(t *testing.T) {
	s := newTestServer(t)
	gameSSFixture(t, s)
	enableSSGameRole(t, s)

	users := specInboundUsers(t, s, "ss-in")
	if got := specUserIDs(users); !slices.Equal(got, []string{"u-ss-traffic#game"}) {
		t.Fatalf("ss game inbound users %v", got)
	}
	shadow := users[0]
	wantSeed := gameSSSeed(s.cfg.SecretKey, "u-ss-traffic", 0)
	if shadow.SSSeed != wantSeed {
		t.Fatalf("shadow ss seed %q, want game-derived %q", shadow.SSSeed, wantSeed)
	}
	wantKey := shadow.SSKey("2022-blake3-aes-128-gcm")
	ownerKey := model.User{SSSeed: "owner-seed-must-not-leak-into-game"}.SSKey("2022-blake3-aes-128-gcm")
	if wantKey == ownerKey {
		t.Fatal("game SS key equals the subscription SS key; the game seed is not in effect")
	}

	// Rotating the game credential (what a game-token reset does)
	// must rotate the SS key too, or old SS game configs would keep
	// authenticating after the reset.
	var owner store.User
	s.st.DB.First(&owner, "id = ?", "u-ss-traffic")
	if err := rotateGameCredential(s.st.DB, &owner); err != nil {
		t.Fatal(err)
	}
	users = specInboundUsers(t, s, "ss-in")
	rotated := users[0]
	if rotated.SSSeed == wantSeed || rotated.SSKey("2022-blake3-aes-128-gcm") == wantKey {
		t.Fatal("SS key did not rotate with the game credential version")
	}
}

func TestGameSSSubscriptionConfig(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	gameSSFixture(t, s)
	enableSSGameRole(t, s)

	code, cfg, raw := getGameConfig(t, srv.URL, "gametok-ss-traffic-00001", "singbox")
	if code != 200 {
		t.Fatalf("traffic user: %d %s", code, raw)
	}
	if got := selectorMembers(t, cfg); !slices.Equal(got, []string{"tokyo"}) {
		t.Fatalf("selector members %v", got)
	}
	var ss map[string]any
	for _, r := range cfg["outbounds"].([]any) {
		if o := r.(map[string]any); o["type"] == "shadowsocks" {
			ss = o
		}
	}
	if ss == nil {
		t.Fatalf("no shadowsocks outbound in game config: %s", raw)
	}
	// The client password must be serverKey:userKey with the user key
	// derived from the game seed — byte-identical to what spec
	// delivery renders into the server config.
	seed := gameSSSeed(s.cfg.SecretKey, "u-ss-traffic", 0)
	wantPW := gameSSServerKey + ":" + model.User{SSSeed: seed}.SSKey("2022-blake3-aes-128-gcm")
	if ss["password"] != wantPW {
		t.Fatalf("ss password %v, want %q", ss["password"], wantPW)
	}
	if strings.Contains(raw, "owner-seed") {
		t.Fatal("config leaks seed material")
	}

	bin := os.Getenv("POLARIS_SINGBOX_BIN")
	if bin == "" {
		t.Skip("POLARIS_SINGBOX_BIN not set")
	}
	path := filepath.Join(t.TempDir(), "game.json")
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "check", "-c", path).CombinedOutput(); err != nil {
		t.Fatalf("sing-box check rejected the SS game config: %v\n%s", err, out)
	}
}
