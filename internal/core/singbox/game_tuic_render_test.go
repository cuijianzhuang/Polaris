package singbox

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core/coretest"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Game TUIC carriage (design game-acceleration §11): a TUIC inbound
// whose user set is the game shadow set renders each shadow under its
// "<user>#game" name with the owner's UUID and the derived game
// credential as password — the exact identity the traffic fold books
// to game_used and the client config authenticates with.
func TestRenderTUICGameShadowUsers(t *testing.T) {
	in := coretest.Inbound(model.CoreSingbox, "game-tuic", 21445,
		model.ProtocolSpec{Type: model.ProtoTUIC}, model.TransportSpec{}, coretest.TLS(t, "t.example.com"))
	in.Users = []model.User{
		{ID: "u1#game", UUID: "10000000-0000-4000-8000-0000000000a1", Password: "game-cred-1"},
		{ID: "u2#game", UUID: "10000000-0000-4000-8000-0000000000a2", Password: "game-cred-2"},
	}
	ib, err := renderInbound(in)
	if err != nil {
		t.Fatal(err)
	}
	if ib["type"] != "tuic" {
		t.Fatalf("type %v", ib["type"])
	}
	raw, ok := ib["users"].([]any)
	if !ok || len(raw) != 2 {
		t.Fatalf("users %v", ib["users"])
	}
	users := []map[string]any{raw[0].(map[string]any), raw[1].(map[string]any)}
	if users[0]["name"] != "u1#game" || users[0]["uuid"] != in.Users[0].UUID || users[0]["password"] != "game-cred-1" {
		t.Fatalf("shadow 0 rendered as %v", users[0])
	}
	if users[1]["name"] != "u2#game" || users[1]["password"] != "game-cred-2" {
		t.Fatalf("shadow 1 rendered as %v", users[1])
	}
}
