package panel

import (
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/gorm/clause"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// WireGuard mesh batch 0 (design wireguard-mesh §8): key material,
// pinned-address allocation, revocation release, and the spec /
// dispatch-block path, end to end at panel level.

func wgFixture(t *testing.T, features []string) (*Server, *apiClient, string, string, string) {
	t.Helper()
	s, _, c := newAdminClient(t)
	db := s.st.DB
	priv, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	db.Create(&store.Node{ID: "n1", Name: "line-jp", AgentFeatures: store.NewJSON(features)})
	db.Create(&store.Inbound{
		ID: "w1", NodeID: "n1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{
			Type: model.ProtoWireGuard, VPNPoolV4: "10.13.0.0/24",
			WGServerPublicKey: pub, WGServerPrivateKey: s.st.Box.Seal(priv),
		}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "nodeIds": []string{"n1"}})
	aliceID := alice["id"].(string)
	return s, c, aliceID, priv, pub
}

// wgKeyFor issues a device key row the way batch 1's issuance will:
// fresh keypair + PSK, secrets sealed at rest. Issuance is an
// upsert on the (user, device) primary key — the design keeps
// exactly one key row per device, replaced in place on re-sign
// (including resurrecting a revoked row).
func wgKeyFor(t *testing.T, s *Server, userID, deviceID string) (store.UserWGKey, string, string) {
	t.Helper()
	priv, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	psk, err := wgPresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	row := store.UserWGKey{
		UserID: userID, DeviceID: deviceID, PubKey: pub,
		PrivKeyEnc: s.st.Box.Seal(priv), PskEnc: s.st.Box.Seal(psk),
	}
	if err := s.st.DB.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row, priv, psk
}

func TestWGKeyPairAndSealing(t *testing.T) {
	s, _, _ := newAdminClient(t)
	priv, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if len(priv) != 44 || len(pub) != 44 || !strings.HasSuffix(priv, "=") || !strings.HasSuffix(pub, "=") {
		t.Fatalf("keys must be 44-char base64: priv=%q pub=%q", priv, pub)
	}
	derived, err := wgPublicKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if derived != pub {
		t.Fatalf("wgPublicKey(priv) = %q, want %q", derived, pub)
	}
	if got := s.st.Box.MustOpen(s.st.Box.Seal(priv)); got != priv {
		t.Fatalf("seal/open roundtrip = %q, want %q", got, priv)
	}
	psk, err := wgPresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(psk) != 44 {
		t.Fatalf("psk must be 44-char base64, got %q", psk)
	}
	priv2, _, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if priv2 == priv {
		t.Fatal("two generated private keys must differ")
	}
}

func TestWGStaticIPAllocationOrderAndStability(t *testing.T) {
	s, c, aliceID, _, _ := wgFixture(t, []string{model.VPNWireGuardFeature})
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)
	wgKeyFor(t, s, aliceID, "")
	wgKeyFor(t, s, bobID, "")

	// Sequential direct calls: allocation order is the call order
	// (the #709 lesson — never infer it from one combined build).
	ip, err := s.wgStaticIPFor(aliceID, "", "w1", "10.13.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if ip != "10.13.0.2" {
		t.Fatalf("alice ip = %q, want 10.13.0.2 (server owns .1)", ip)
	}
	if again, _ := s.wgStaticIPFor(aliceID, "", "w1", "10.13.0.0/24"); again != ip {
		t.Fatalf("repeat allocation = %q, want stable %q", again, ip)
	}
	ipBob, err := s.wgStaticIPFor(bobID, "", "w1", "10.13.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if ipBob != "10.13.0.3" {
		t.Fatalf("bob ip = %q, want 10.13.0.3", ipBob)
	}

	// A config-only row (subnets written before any address was
	// assigned) is completed in place, subnets preserved.
	sub, _ := json.Marshal([]string{"192.168.7.0/24"})
	if err := s.st.DB.Create(&store.WGStaticIP{UserID: aliceID, DeviceID: "dev2", InboundID: "w1", Subnets: string(sub)}).Error; err != nil {
		t.Fatal(err)
	}
	ipDev, err := s.wgStaticIPFor(aliceID, "dev2", "w1", "10.13.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if ipDev != "10.13.0.4" {
		t.Fatalf("dev2 ip = %q, want 10.13.0.4", ipDev)
	}
	var row store.WGStaticIP
	if err := s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?", aliceID, "dev2", "w1").Error; err != nil {
		t.Fatal(err)
	}
	if got := wgSubnetList(row); len(got) != 1 || got[0] != "192.168.7.0/24" {
		t.Fatalf("subnets after completion = %v, want [192.168.7.0/24]", got)
	}

	// Release returns the address to the pool: the next device
	// takes the smallest free one again (#708 discipline).
	if err := releaseWGStaticIPs(s.st.DB, bobID, ""); err != nil {
		t.Fatal(err)
	}
	_, carol := c.do("POST", "/users", map[string]any{"username": "carol", "nodeIds": []string{"n1"}})
	carolID := carol["id"].(string)
	wgKeyFor(t, s, carolID, "")
	ipCarol, err := s.wgStaticIPFor(carolID, "", "w1", "10.13.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if ipCarol != "10.13.0.3" {
		t.Fatalf("carol ip = %q, want released 10.13.0.3", ipCarol)
	}
}

func TestWGRevokeKeyReleasesIPAndResignKeepsAddress(t *testing.T) {
	s, _, aliceID, _, _ := wgFixture(t, []string{model.VPNWireGuardFeature})
	row, _, _ := wgKeyFor(t, s, aliceID, "")
	ip, err := s.wgStaticIPFor(aliceID, "", "w1", "10.13.0.0/24")
	if err != nil {
		t.Fatal(err)
	}

	// Re-signing replaces the key material in place (same
	// user+device row); the pinned address is keyed by identity,
	// not by key, so it must not move.
	_, newPub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Model(&store.UserWGKey{}).
		Where("user_id = ? AND device_id = ?", aliceID, "").
		Update("pub_key", newPub).Error; err != nil {
		t.Fatal(err)
	}
	if again, _ := s.wgStaticIPFor(aliceID, "", "w1", "10.13.0.0/24"); again != ip {
		t.Fatalf("after re-sign ip = %q, want unchanged %q", again, ip)
	}
	_ = row

	// Revocation marks the key dead and releases the address in
	// the same transaction.
	if _, err := s.revokeWGKeyAndRelease(aliceID, ""); err != nil {
		t.Fatal(err)
	}
	byUser, err := s.activeWGKeysByUser()
	if err != nil {
		t.Fatal(err)
	}
	if len(byUser[aliceID]) != 0 {
		t.Fatalf("revoked key still active: %+v", byUser[aliceID])
	}
	var count int64
	if err := s.st.DB.Model(&store.WGStaticIP{}).Where("user_id = ?", aliceID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("static IP rows after revoke = %d, want 0", count)
	}
	// A fresh key for the same device re-takes the freed address.
	wgKeyFor(t, s, aliceID, "")
	if got, _ := s.wgStaticIPFor(aliceID, "", "w1", "10.13.0.0/24"); got != ip {
		t.Fatalf("re-issued ip = %q, want freed %q", got, ip)
	}
}

func TestWGSpecPeerMaterial(t *testing.T) {
	s, c, aliceID, serverPriv, serverPub := wgFixture(t, []string{model.VPNWireGuardFeature})
	keyRow, _, psk := wgKeyFor(t, s, aliceID, "")
	// Announced subnets live on the static-IP row.
	if _, err := s.wgStaticIPFor(aliceID, "", "w1", "10.13.0.0/24"); err != nil {
		t.Fatal(err)
	}
	sub, _ := json.Marshal([]string{"192.168.7.0/24"})
	if err := s.st.DB.Model(&store.WGStaticIP{}).
		Where("user_id = ? AND device_id = ? AND inbound_id = ?", aliceID, "", "w1").
		Update("subnets", string(sub)).Error; err != nil {
		t.Fatal(err)
	}
	// Bob holds no key: he must not appear. Carol's key is revoked:
	// she must not appear either.
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	_ = bob
	_, carol := c.do("POST", "/users", map[string]any{"username": "carol", "nodeIds": []string{"n1"}})
	carolID := carol["id"].(string)
	wgKeyFor(t, s, carolID, "")
	if _, err := s.revokeWGKeyAndRelease(carolID, ""); err != nil {
		t.Fatal(err)
	}

	in := specInbound(t, s, "w1")
	if in == nil {
		t.Fatal("wireguard inbound missing from spec")
	}
	if in.Protocol.WGServerPrivateKey != serverPriv {
		t.Fatalf("server private key not resolved into spec (sealed at rest, plain in spec)")
	}
	if in.Protocol.WGServerPublicKey != serverPub {
		t.Fatalf("server public key = %q, want %q", in.Protocol.WGServerPublicKey, serverPub)
	}
	if in.Protocol.EffectiveWGMTU() != model.DefaultWGMTU {
		t.Fatalf("effective MTU = %d, want default %d", in.Protocol.EffectiveWGMTU(), model.DefaultWGMTU)
	}
	if len(in.Users) != 1 {
		t.Fatalf("spec users = %+v, want only alice's device", in.Users)
	}
	u := in.Users[0]
	if u.ID != aliceID || u.WGPubKey != keyRow.PubKey {
		t.Fatalf("peer identity = %+v, want alice with her key", u)
	}
	if u.WGPresharedKey != psk {
		t.Fatalf("peer PSK not decrypted into spec")
	}
	if u.VPNStaticIP != "10.13.0.2" {
		t.Fatalf("peer pinned ip = %q, want 10.13.0.2", u.VPNStaticIP)
	}
	if len(u.WGSubnets) != 1 || u.WGSubnets[0] != "192.168.7.0/24" {
		t.Fatalf("peer subnets = %v, want [192.168.7.0/24]", u.WGSubnets)
	}
	// The inbound view (admin API) must never leak the server
	// private key.
	view := s.inboundView(mustInbound(t, s, "w1"), map[string]string{}, map[string][]store.User{})
	if view.Protocol.V.WGServerPrivateKey != "" {
		t.Fatal("inbound view leaks the WireGuard server private key")
	}
	if view.Protocol.V.WGServerPublicKey != serverPub {
		t.Fatal("inbound view should keep the server public key visible")
	}
}

func mustInbound(t *testing.T, s *Server, id string) store.Inbound {
	t.Helper()
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func TestWGDispatchBlockFeature(t *testing.T) {
	s, _, _, _, _ := wgFixture(t, nil)
	if in := specInbound(t, s, "w1"); in != nil {
		t.Fatal("wireguard inbound dispatched without vpn-wireguard-v1")
	}
	if got := dispatchBlocks(t, s)["w1"]; got != "feature:"+model.VPNWireGuardFeature {
		t.Fatalf("block = %q, want feature:%s", got, model.VPNWireGuardFeature)
	}
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatal(err)
	}
	if got := storedBlock(t, s, "w1"); got != "feature:"+model.VPNWireGuardFeature {
		t.Fatalf("stored block = %q, want feature:%s", got, model.VPNWireGuardFeature)
	}
	var found *dispatchBlockNote
	for _, v := range s.nodeViews() {
		if v.ID == "n1" {
			for i := range v.DispatchBlocks {
				if v.DispatchBlocks[i].InboundID == "w1" {
					found = &v.DispatchBlocks[i]
				}
			}
		}
	}
	if found == nil || found.Tag != "wg-jp" || found.Core != model.CoreWireGuard {
		t.Fatalf("node view dispatch blocks = %+v", found)
	}
}

func TestWGDispatchBlockMissingKeypair(t *testing.T) {
	s, _, _ := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", AgentFeatures: store.NewJSON([]string{model.VPNWireGuardFeature})})
	// A row whose server keypair was never generated (the API
	// generates one on save; this is the broken state the gate
	// exists for).
	db.Create(&store.Inbound{
		ID: "w1", NodeID: "n1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoWireGuard, VPNPoolV4: "10.13.0.0/24"}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	if in := specInbound(t, s, "w1"); in != nil {
		t.Fatal("wireguard inbound without a server keypair was dispatched")
	}
	if got := dispatchBlocks(t, s)["w1"]; got != "wgkey" {
		t.Fatalf("block = %q, want wgkey", got)
	}
}

func TestWGPrepareInboundGeneratesKeypair(t *testing.T) {
	s, _, _ := newAdminClient(t)
	m := &model.Inbound{
		ID: "w1", NodeID: "n1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820,
		Protocol: model.ProtocolSpec{Type: model.ProtoWireGuard, VPNPoolV4: "10.13.0.0/24"},
	}
	if err := s.prepareInbound(m); err != nil {
		t.Fatal(err)
	}
	if m.Protocol.WGServerPrivateKey == "" || m.Protocol.WGServerPublicKey == "" {
		t.Fatal("prepareInbound must generate the server keypair")
	}
	derived, err := wgPublicKey(m.Protocol.WGServerPrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if derived != m.Protocol.WGServerPublicKey {
		t.Fatalf("generated public key %q does not match private key (derived %q)", m.Protocol.WGServerPublicKey, derived)
	}
	// An empty pool is a hard error with the operator-facing text.
	m2 := &model.Inbound{
		ID: "w2", NodeID: "n1", Tag: "wg-jp2", Core: model.CoreWireGuard, Port: 51821,
		Protocol: model.ProtocolSpec{Type: model.ProtoWireGuard},
	}
	if err := s.prepareInbound(m2); err == nil {
		t.Fatal("prepareInbound must reject a WireGuard inbound without a pool")
	}
}
