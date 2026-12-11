package panel

import (
	"slices"
	"strings"
	"testing"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Batch 4: time-plan session metering (design D6). Session deltas ride
// traffic batches through ingestTraffic; the fold credits per-session
// ceiling minutes against the wall-clock cap, charges only the
// difference, and stamps exhaustion plan-A style.

func gameDelta(session, identity string, seconds int64, seq uint64, collectedAt int64, closed bool) *polarisv1.GameSessionDelta {
	return &polarisv1.GameSessionDelta{
		SessionId: session, Identity: identity, Seconds: seconds,
		Seq: seq, CollectedAt: collectedAt, Closed: closed,
	}
}

func gameBatch(id, epoch string, seq uint64, ds ...*polarisv1.GameSessionDelta) *polarisv1.TrafficBatch {
	return &polarisv1.TrafficBatch{BatchId: id, Epoch: epoch, Seq: seq, GameSessions: ds}
}

func ingestGame(t *testing.T, s *Server, nodeID string, allowed map[string]bool, bs ...*polarisv1.TrafficBatch) {
	t.Helper()
	if _, _, err := s.ingestTraffic(nodeID, bs, allowed); err != nil {
		t.Fatal(err)
	}
}

func gameSessionRow(t *testing.T, s *Server, nodeID, sessionID string) store.GameSession {
	t.Helper()
	var row store.GameSession
	if err := s.st.DB.First(&row, "node_id = ? AND session_id = ?", nodeID, sessionID).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func gameUserRow(t *testing.T, s *Server, id string) store.User {
	t.Helper()
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return u
}

var gameAllowedTime = map[string]bool{"u-time#game": true}

// Open → accrue → close: minutes are the per-session ceiling of the
// credited cumulative, charged incrementally as deltas arrive.
func TestGameSessionFoldLifecycle(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	t0 := time.Now().UTC().Add(-time.Hour).Unix()

	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb1", "ge1", 1,
		gameDelta("sA", "u-time#game", 30, 1, t0, false)))
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 60 {
		t.Fatalf("after 30s: used %d, want 60 (one ceiling minute)", u.GameTimeUsedSec)
	}
	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb2", "ge1", 2,
		gameDelta("sA", "u-time#game", 90, 2, t0+60, false)))
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 120 {
		t.Fatalf("after 90s: used %d, want 120", u.GameTimeUsedSec)
	}
	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb3", "ge1", 3,
		gameDelta("sA", "u-time#game", 90, 3, t0+60, true)))
	row := gameSessionRow(t, s, "n1", "sA")
	if row.State != "closed" || row.CloseReason != "disconnect" {
		t.Fatalf("row state %q reason %q", row.State, row.CloseReason)
	}
	if row.ReportedSec != 90 || row.CreditedSec != 90 || row.BilledMin != 2 {
		t.Fatalf("row reported %d credited %d billed %d", row.ReportedSec, row.CreditedSec, row.BilledMin)
	}
	if row.EndedAt == nil || row.EndedAt.Unix() != t0+60 {
		t.Fatalf("endedAt %v", row.EndedAt)
	}
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 120 {
		t.Fatalf("after close: used %d, want 120", u.GameTimeUsedSec)
	}
}

// A session that opens and closes inside one report still bills its
// minimum minute — the auth event guarantees it existed (D6).
func TestGameSessionFoldShortSession(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	t0 := time.Now().UTC().Add(-time.Hour).Unix()

	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb1", "ge1", 1,
		gameDelta("sS", "u-time#game", 5, 1, t0, true)))
	row := gameSessionRow(t, s, "n1", "sS")
	if row.State != "closed" || row.BilledMin != 1 {
		t.Fatalf("row state %q billed %d", row.State, row.BilledMin)
	}
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 60 {
		t.Fatalf("used %d, want 60", u.GameTimeUsedSec)
	}
}

// Connection weighting: two parallel connections accrue two seconds
// per wall second, and pass the cap when the CollectedAt span
// supports the claim (weight cap = the entitlement's device count).
func TestGameSessionFoldWeighted(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	mkGameUser(t, s, &store.User{ID: "u-time2", Username: "u-time2", UUID: "uuid-u-time2", Password: "pw",
		SubToken: "subtok-time2-000000001", GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameDevices: 2, GameTimeLimitSec: 100 * 3600}})
	allowed := map[string]bool{"u-time2#game": true}
	t0 := time.Now().UTC().Add(-time.Hour).Unix()

	d1 := gameDelta("sW", "u-time2#game", 120, 1, t0, false)
	d1.Conns, d1.PeakConns = 2, 2
	ingestGame(t, s, "n1", allowed, gameBatch("gb1", "ge1", 1, d1))
	d2 := gameDelta("sW", "u-time2#game", 240, 2, t0+120, false)
	d2.Conns, d2.PeakConns = 2, 2
	ingestGame(t, s, "n1", allowed, gameBatch("gb2", "ge1", 2, d2))

	row := gameSessionRow(t, s, "n1", "sW")
	if row.CreditedSec != 240 || row.BilledMin != 4 || row.PeakConns != 2 {
		t.Fatalf("row credited %d billed %d peak %d", row.CreditedSec, row.BilledMin, row.PeakConns)
	}
	if u := gameUserRow(t, s, "u-time2"); u.GameTimeUsedSec != 240 {
		t.Fatalf("used %d, want 240", u.GameTimeUsedSec)
	}
}

// The cap cuts both ways: an over-claim beyond the CollectedAt span
// (times the weight cap, plus one period) is clamped, while a
// legitimate backlog retransmission — accrued long ago, delivered
// late — is credited in full because the cap reads CollectedAt, not
// arrival time.
func TestGameSessionFoldCap(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	mkGameUser(t, s, &store.User{ID: "u-time2", Username: "u-time2", UUID: "uuid-u-time2", Password: "pw",
		SubToken: "subtok-time2-000000001", GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameDevices: 2, GameTimeLimitSec: 100 * 3600}})
	allowed := map[string]bool{"u-time2#game": true}
	t0 := time.Now().UTC().Add(-2 * time.Hour).Unix()

	// Over-claim: 100000 seconds inside a 60-second span, weight 2 →
	// credited (60+20)*2 = 160.
	ingestGame(t, s, "n1", allowed, gameBatch("gb1", "ge1", 1,
		gameDelta("sC", "u-time2#game", 100000, 1, t0, false)))
	ingestGame(t, s, "n1", allowed, gameBatch("gb2", "ge1", 2,
		gameDelta("sC", "u-time2#game", 100000, 2, t0+60, false)))
	row := gameSessionRow(t, s, "n1", "sC")
	if row.ReportedSec != 100000 || row.CreditedSec != 160 || row.BilledMin != 3 {
		t.Fatalf("over-claim: reported %d credited %d billed %d", row.ReportedSec, row.CreditedSec, row.BilledMin)
	}

	// Backlog: 600 seconds accrued over a 600-second CollectedAt
	// span, ingested two hours later — credited in full.
	ingestGame(t, s, "n1", allowed, gameBatch("gb3", "ge1", 3,
		gameDelta("sB", "u-time2#game", 300, 1, t0, false),
		gameDelta("sB", "u-time2#game", 600, 2, t0+600, false)))
	row = gameSessionRow(t, s, "n1", "sB")
	if row.CreditedSec != 600 || row.BilledMin != 10 {
		t.Fatalf("backlog: credited %d billed %d", row.CreditedSec, row.BilledMin)
	}
}

// Exactly-once, twice over: a redelivered batch is dropped by the
// queue cursor, and a lower per-session sequence arriving in a fresh
// batch is dropped by the session row — neither double-charges.
func TestGameSessionFoldIdempotent(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	t0 := time.Now().UTC().Add(-time.Hour).Unix()

	b1 := gameBatch("gb1", "ge1", 1, gameDelta("sI", "u-time#game", 70, 5, t0, false))
	ingestGame(t, s, "n1", gameAllowedTime, b1)
	ingestGame(t, s, "n1", gameAllowedTime, b1) // redelivery: cursor dup
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 120 {
		t.Fatalf("after redelivery: used %d, want 120", u.GameTimeUsedSec)
	}
	// A stale delta (seq 3 < folded 5) in a new batch changes nothing.
	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb2", "ge1", 2,
		gameDelta("sI", "u-time#game", 9999, 3, t0+9999, false)))
	row := gameSessionRow(t, s, "n1", "sI")
	if row.CreditedSec != 70 || row.LastSeq != 5 {
		t.Fatalf("stale delta applied: credited %d lastSeq %d", row.CreditedSec, row.LastSeq)
	}
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 120 {
		t.Fatalf("after stale delta: used %d, want 120", u.GameTimeUsedSec)
	}
	// Identities the node does not serve are not folded at all.
	ingestGame(t, s, "n1", map[string]bool{}, gameBatch("gb3", "ge1", 3,
		gameDelta("sX", "u-time#game", 90, 1, t0, false)))
	var n int64
	s.st.DB.Model(&store.GameSession{}).Where("session_id = ?", "sX").Count(&n)
	if n != 0 {
		t.Fatal("session folded for an identity outside the node's served set")
	}
}

// Agent restart: the silent session is closed agent_lost by the
// sweep with its credited amounts untouched, and the new process's
// sessions (fresh ids) meter independently.
func TestGameSessionAgentLostSweep(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	t0 := time.Now().UTC().Add(-time.Hour).Unix()

	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb1", "ge1", 1,
		gameDelta("sOld", "u-time#game", 30, 1, t0, false)))
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 60 {
		t.Fatalf("used %d, want 60", u.GameTimeUsedSec)
	}
	// Silence for well over two report periods. Truncated to
	// microseconds: PostgreSQL timestamptz cannot store the nanosecond
	// tail, and the sweep derives ended_at from the stored value.
	stale := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Microsecond)
	if err := s.st.DB.Model(&store.GameSession{}).Where("session_id = ?", "sOld").
		Update("last_seen_at", stale).Error; err != nil {
		t.Fatal(err)
	}
	s.closeStaleGameSessions()
	row := gameSessionRow(t, s, "n1", "sOld")
	if row.State != "closed" || row.CloseReason != "agent_lost" {
		t.Fatalf("row state %q reason %q", row.State, row.CloseReason)
	}
	if row.EndedAt == nil || !row.EndedAt.Equal(stale.Add(gameSessionPeriod)) {
		t.Fatalf("endedAt %v, want lastSeen+period", row.EndedAt)
	}
	if row.CreditedSec != 30 {
		t.Fatalf("credited moved on agent_lost close: %d", row.CreditedSec)
	}
	// The restarted agent's new session bills on its own row.
	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb2", "ge2", 1,
		gameDelta("sNew", "u-time#game", 45, 1, time.Now().UTC().Unix(), false)))
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 120 {
		t.Fatalf("used %d, want 120 (60 old + 60 new)", u.GameTimeUsedSec)
	}
}

// Exhaustion, plan A: crossing the limit stamps GameExhaustedAt and
// the identity leaves the spec (new sessions refused), while the
// still-open session's tail keeps folding — charged, never clawed
// back, never force-disconnected.
func TestGameSessionExhaustion(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	mkGameUser(t, s, &store.User{ID: "u-short", Username: "u-short", UUID: "uuid-u-short", Password: "pw",
		SubToken: "subtok-short-0000000001", GameToken: "gametok-short-0000000001", GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameTimeLimitSec: 180}})
	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "n1").
		Update("agent_features", store.NewJSON([]string{model.GameTimeFeature})).Error; err != nil {
		t.Fatal(err)
	}
	enableGameRole(t, s, "pubg-krjp")
	if got := specUserIDs(specInboundUsers(t, s, "g-in")); !slices.Contains(got, "u-short#game") {
		t.Fatalf("before exhaustion: game users %v", got)
	}
	allowed := map[string]bool{"u-short#game": true}
	t0 := time.Now().UTC().Add(-time.Hour).Unix()
	ingestGame(t, s, "n1", allowed, gameBatch("gb1", "ge1", 1,
		gameDelta("sE", "u-short#game", 130, 1, t0, false)))
	ingestGame(t, s, "n1", allowed, gameBatch("gb2", "ge1", 2,
		gameDelta("sE", "u-short#game", 200, 2, t0+120, false)))
	u := gameUserRow(t, s, "u-short")
	if u.GameTimeUsedSec != 240 || u.GameExhaustedAt == nil {
		t.Fatalf("used %d exhaustedAt %v", u.GameTimeUsedSec, u.GameExhaustedAt)
	}
	if got := specUserIDs(specInboundUsers(t, s, "g-in")); slices.Contains(got, "u-short#game") {
		t.Fatalf("after exhaustion: identity still served %v", got)
	}
	// The tail of the open session still folds (plan A allowance).
	ingestGame(t, s, "n1", allowed, gameBatch("gb3", "ge1", 3,
		gameDelta("sE", "u-short#game", 260, 3, t0+180, true)))
	if u := gameUserRow(t, s, "u-short"); u.GameTimeUsedSec != 300 {
		t.Fatalf("tail: used %d, want 300", u.GameTimeUsedSec)
	}
	if row := gameSessionRow(t, s, "n1", "sE"); row.State != "closed" {
		t.Fatalf("tail row state %q", row.State)
	}
}

// Fail-closed capability gate, both surfaces: without game-time-v1
// the time user is neither in the spec nor in a rendered config;
// with it, both serve. Traffic users are unaffected either way.
func TestGameTimeCapabilityGate(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-krjp")

	got := specUserIDs(specInboundUsers(t, s, "g-in"))
	if slices.Contains(got, "u-time#game") {
		t.Fatalf("no-feature node received the time user: %v", got)
	}
	if !slices.Contains(got, "u-traffic#game") {
		t.Fatalf("traffic user missing without the feature: %v", got)
	}
	code, cfg, raw := getGameConfig(t, srv.URL, "gametok-time-00000000003", "")
	if code != 200 {
		t.Fatalf("time user config: %d %s", code, raw)
	}
	if members := selectorMembers(t, cfg); slices.Contains(members, "tokyo") {
		t.Fatalf("time user config served on a no-feature node: %s", raw)
	}
	if !strings.Contains(raw, "暂无可用的游戏节点") {
		t.Fatalf("expected the no-capable-node reason placeholder: %s", raw)
	}

	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "n1").
		Update("agent_features", store.NewJSON([]string{model.GameTimeFeature})).Error; err != nil {
		t.Fatal(err)
	}
	got = specUserIDs(specInboundUsers(t, s, "g-in"))
	for _, want := range []string{"u-time#game", "u-traffic#game", "u-traffic-all#game"} {
		if !slices.Contains(got, want) {
			t.Fatalf("capable node: game users %v, missing %s", got, want)
		}
	}
	_, cfg, raw = getGameConfig(t, srv.URL, "gametok-time-00000000003", "")
	if members := selectorMembers(t, cfg); !slices.Contains(members, "tokyo") {
		t.Fatalf("time user config on capable node: %s", raw)
	}
}

// A usage reset mid-session forgives the minutes already billed but
// does not double-charge them when the session's next delta arrives:
// the session row's billed baseline carries the difference.
func TestGameSessionResetMidSession(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	t0 := time.Now().UTC().Add(-time.Hour).Unix()

	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb1", "ge1", 1,
		gameDelta("sR", "u-time#game", 90, 1, t0, false)))
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 120 {
		t.Fatalf("used %d, want 120", u.GameTimeUsedSec)
	}
	// What the admin reset endpoint writes to the user row.
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", "u-time").
		Updates(gameUsageCleared(time.Now().UTC())).Error; err != nil {
		t.Fatal(err)
	}
	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb2", "ge1", 2,
		gameDelta("sR", "u-time#game", 150, 2, t0+60, false)))
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 60 {
		t.Fatalf("after reset + next delta: used %d, want 60 (only the new minute)", u.GameTimeUsedSec)
	}
}

// Sessions of one user on two nodes fold into the same counter
// without losing each other's minutes.
func TestGameSessionCrossNode(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	t0 := time.Now().UTC().Add(-time.Hour).Unix()

	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb1", "ge1", 1,
		gameDelta("sN1", "u-time#game", 90, 1, t0, false)))
	ingestGame(t, s, "n2", gameAllowedTime, gameBatch("gb1", "ge1", 1,
		gameDelta("sN2", "u-time#game", 30, 1, t0, false)))
	ingestGame(t, s, "n1", gameAllowedTime, gameBatch("gb2", "ge1", 2,
		gameDelta("sN1", "u-time#game", 150, 2, t0+60, false)))
	ingestGame(t, s, "n2", gameAllowedTime, gameBatch("gb2", "ge1", 2,
		gameDelta("sN2", "u-time#game", 90, 2, t0+60, true)))
	if u := gameUserRow(t, s, "u-time"); u.GameTimeUsedSec != 300 {
		t.Fatalf("used %d, want 300 (3 min node1 + 2 min node2)", u.GameTimeUsedSec)
	}
}

// A traffic-mode identity's sessions are recorded (the agent cannot
// tell modes apart) but never charged to the time pool, and the
// session row's baseline advances so a later switch to a time plan
// does not retro-bill them.
func TestGameSessionTrafficIdentityNotCharged(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	t0 := time.Now().UTC().Add(-time.Hour).Unix()
	allowed := map[string]bool{"u-traffic#game": true}

	ingestGame(t, s, "n1", allowed, gameBatch("gb1", "ge1", 1,
		gameDelta("sT", "u-traffic#game", 300, 1, t0, false)))
	row := gameSessionRow(t, s, "n1", "sT")
	if row.BilledMin != 1 { // (20s period + 0 span) * weight 2 = 40 credited → 1 minute of baseline
		t.Fatalf("baseline billed %d, want 1", row.BilledMin)
	}
	if u := gameUserRow(t, s, "u-traffic"); u.GameTimeUsedSec != 0 {
		t.Fatalf("traffic user charged %d time seconds", u.GameTimeUsedSec)
	}
}
