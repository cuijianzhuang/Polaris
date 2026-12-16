package singbox

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core/coretest"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Game Shadowsocks carriage (design game-acceleration §11 batch 2):
// a 2022 SS inbound whose user set is the game shadow set renders
// each shadow's key from the shadow's game-scoped SSSeed — the same
// derivation the client config uses, so the two sides meet.
func TestRenderSSGameShadowUsers(t *testing.T) {
	in := coretest.Inbound(model.CoreSingbox, "game-ss", 21447,
		model.ProtocolSpec{Type: model.ProtoShadowsocks, Method: "2022-blake3-aes-128-gcm",
			ServerKey: "Ar9iPjxjvKbx8PmqXbX5Sg=="},
		model.TransportSpec{}, model.SecuritySpec{})
	in.Users = []model.User{
		{ID: "u1#game", SSSeed: "game-seed-1"},
		{ID: "u2#game", SSSeed: "game-seed-2"},
	}
	ib, err := renderInbound(in)
	if err != nil {
		t.Fatal(err)
	}
	if ib["type"] != "shadowsocks" || ib["password"] != "Ar9iPjxjvKbx8PmqXbX5Sg==" {
		t.Fatalf("inbound head %v", ib)
	}
	raw, ok := ib["users"].([]any)
	if !ok || len(raw) != 2 {
		t.Fatalf("users %v", ib["users"])
	}
	for i, u := range in.Users {
		got := raw[i].(map[string]any)
		if got["name"] != u.ID || got["password"] != u.SSKey("2022-blake3-aes-128-gcm") {
			t.Fatalf("shadow %d rendered as %v", i, got)
		}
	}
}
