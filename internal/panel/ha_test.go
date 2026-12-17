package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cuijianzhuang/polaris/internal/secret"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// haReplayState asserts the replication fields both HA endpoints return,
// for the current dialect: null on SQLite (no replication queries there),
// live values on PostgreSQL (a real inRecovery flag, and a lag that is null
// while the primary has nothing to replay).
func haReplayState(t *testing.T, s *Server, out map[string]any) {
	t.Helper()
	if !s.haIsPostgres() {
		if out["inRecovery"] != nil || out["replayLagSeconds"] != nil {
			t.Fatalf("replication state must be null on SQLite: %v", out)
		}
		return
	}
	if _, ok := out["inRecovery"].(bool); !ok {
		t.Fatalf("inRecovery on PostgreSQL must be a bool: %v", out["inRecovery"])
	}
	if lag := out["replayLagSeconds"]; lag != nil {
		if _, ok := lag.(float64); !ok {
			t.Fatalf("replayLagSeconds on PostgreSQL must be a number or null: %v", lag)
		}
	}
}

// TestHAJoinTokenFlow covers the whole join-token lifecycle: minting via the
// admin API, fetching the join config with the token alone (no admin login),
// registering a peer (which consumes the token), and minting a new token
// voiding unused ones.
func TestHAJoinTokenFlow(t *testing.T) {
	s, _, c := newAdminClient(t)
	anon := &apiClient{t: t, base: c.base}

	code, out := c.do("POST", "/ha/token", nil)
	if code != 200 || out["token"] == "" {
		t.Fatalf("issue token %d %v", code, out)
	}
	tok := out["token"].(string)
	if !strings.Contains(out["command"].(string), "ha-join "+tok) {
		t.Fatalf("join command does not carry the token: %v", out["command"])
	}

	// The join config needs the token only, no admin session.
	anon.tok = tok
	code, out = anon.do("GET", "/ha/join-config", nil)
	if code != 200 {
		t.Fatalf("join-config %d %v", code, out)
	}
	if out["secret_key"] != "x" || out["panel_version"] != Version {
		t.Fatalf("join-config bundle: %v", out)
	}
	if out["wg_ip"] != "10.8.0.2" {
		t.Fatalf("join-config wg_ip: %v", out["wg_ip"])
	}
	// pg_version is the major version on PostgreSQL ("16") and empty on
	// SQLite (no server version to report).
	if s.haIsPostgres() {
		v, _ := out["pg_version"].(string)
		if v == "" || strings.Trim(v, "0123456789") != "" {
			t.Fatalf("join-config pg_version on PostgreSQL: %v", out["pg_version"])
		}
	} else if out["pg_version"] != "" {
		t.Fatalf("join-config pg_version on SQLite: %v", out["pg_version"])
	}
	// pg_collate is the primary's LC_COLLATE. The standby inherits it with
	// pg_basebackup and cannot start when its OS lacks that locale, so the
	// bundle has to carry it for the installer to check before the copy.
	if s.haIsPostgres() {
		if v, _ := out["pg_collate"].(string); v == "" {
			t.Fatalf("join-config pg_collate on PostgreSQL: %v", out["pg_collate"])
		}
	} else if out["pg_collate"] != "" {
		t.Fatalf("join-config pg_collate on SQLite: %v", out["pg_collate"])
	}
	// pg_collates carries every distinct LC_COLLATE in the primary's
	// cluster, not just the polaris database's: pg_basebackup copies the
	// whole cluster, so the standby needs template1's collation too. It
	// must contain pg_collate (the current database is one of the
	// cluster's databases).
	if s.haIsPostgres() {
		collates, _ := out["pg_collates"].([]any)
		if len(collates) == 0 {
			t.Fatalf("join-config pg_collates on PostgreSQL: %v", out["pg_collates"])
		}
		pgCollate, _ := out["pg_collate"].(string)
		found := false
		for _, c := range collates {
			if cv, _ := c.(string); cv == pgCollate {
				found = true
			}
		}
		if !found {
			t.Fatalf("join-config pg_collates %v does not contain pg_collate %q", out["pg_collates"], pgCollate)
		}
	} else if collates, _ := out["pg_collates"].([]any); len(collates) != 0 {
		t.Fatalf("join-config pg_collates on SQLite: %v", out["pg_collates"])
	}
	if wg, ok := out["wg"].(map[string]any); !ok || wg["port"] != float64(51820) {
		t.Fatalf("join-config wg: %v", out["wg"])
	}

	// Registering the peer consumes the token in the same transaction.
	code, out = anon.do("POST", "/ha/peers", map[string]any{
		"wg_ip": "10.8.0.2", "pubkey": strings.Repeat("A", 44), "endpoint": "45.78.33.200",
	})
	if code != 200 {
		t.Fatalf("register peer %d %v", code, out)
	}
	code, out = anon.do("GET", "/ha/join-config", nil)
	if code != 401 {
		t.Fatalf("join-config after use: %d %v", code, out)
	}
	var row store.HAJoinToken
	if err := s.st.DB.First(&row, "token_hash = ?", hashToken(tok)).Error; err != nil {
		t.Fatal(err)
	}
	if row.UsedAt == nil || row.UsedByWGIP != "10.8.0.2" {
		t.Fatalf("token not marked used: %+v", row)
	}
	code, out = c.do("GET", "/ha/peers", nil)
	if code != 200 {
		t.Fatalf("list peers %d %v", code, out)
	}
	peers := out["peers"].([]any)
	if len(peers) != 1 || peers[0].(map[string]any)["wgIp"] != "10.8.0.2" {
		t.Fatalf("peers: %v", peers)
	}

	// Minting again voids the previous unused token.
	_, out = c.do("POST", "/ha/token", nil)
	first := out["token"].(string)
	_, out = c.do("POST", "/ha/token", nil)
	second := out["token"].(string)
	anon.tok = first
	if code, _ := anon.do("GET", "/ha/join-config", nil); code != 401 {
		t.Fatalf("voided token still worked: %d", code)
	}
	anon.tok = second
	if code, _ := anon.do("GET", "/ha/join-config", nil); code != 200 {
		t.Fatalf("fresh token rejected: %d", code)
	}
}

// TestHAJoinTokenRejected covers unknown, expired and missing tokens. The
// failure must not reveal which case it is, nor echo the token.
func TestHAJoinTokenRejected(t *testing.T) {
	s, _, c := newAdminClient(t)
	anon := &apiClient{t: t, base: c.base}
	now := time.Now().UTC()
	expired := "expired-token"
	s.st.DB.Create(&store.HAJoinToken{ID: store.NewID(), TokenHash: hashToken(expired),
		CreatedBy: "test", CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(-time.Minute)})

	for _, tok := range []string{"", "no-such-token", expired} {
		anon.tok = tok
		code, out := anon.do("GET", "/ha/join-config", nil)
		if code != 401 || out["error"] != "invalid or expired token" {
			t.Fatalf("token %q: %d %v", tok, code, out)
		}
	}
	if code, _ := anon.do("POST", "/ha/peers", map[string]any{"wg_ip": "10.8.0.3", "pubkey": "x"}); code != 401 {
		t.Fatalf("register without a valid token: %d", code)
	}
}

// TestHACFTokenSealed stores the Cloudflare token sealed and never echoes
// it back; the join config can still serve it to a valid token.
func TestHACFTokenSealed(t *testing.T) {
	s, _, c := newAdminClient(t)
	const cfToken = "cf-test-token-123"
	code, out := c.do("POST", "/ha/cf-token", map[string]any{"token": cfToken})
	if code != 200 || out["ok"] != true {
		t.Fatalf("save cf-token %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), cfToken) {
		t.Fatalf("response echoes the token: %s", raw)
	}
	var row store.ClusterSecret
	if err := s.st.DB.First(&row, "name = ?", "cf_api_token").Error; err != nil {
		t.Fatal(err)
	}
	if row.Value == cfToken || row.Value == "" {
		t.Fatalf("cf token stored in plaintext or empty")
	}
	if got := s.st.Box.MustOpen(row.Value); got != cfToken {
		t.Fatalf("sealed cf token does not open: %q", got)
	}

	_, out = c.do("POST", "/ha/token", nil)
	anon := &apiClient{t: t, base: c.base, tok: out["token"].(string)}
	code, out = anon.do("GET", "/ha/join-config", nil)
	if code != 200 || out["cf_api_token"] != cfToken {
		t.Fatalf("join-config cf token: %d %v", code, out)
	}
}

// TestHAStatus returns the member list, the leader and the replication
// state for the current dialect (null on SQLite, live values on
// PostgreSQL: replication queries only exist there).
func TestHAStatus(t *testing.T) {
	s, _, c := newAdminClient(t)
	now := time.Now().UTC()
	s.st.DB.Create(&store.ClusterMember{InstanceID: "m1", MemberID: "mid1", Host: "h1",
		Version: "v0.1.260", Edition: "pro", StartedAt: now, SeenAt: now})
	code, out := c.do("GET", "/ha/status", nil)
	if code != 200 {
		t.Fatalf("status %d %v", code, out)
	}
	if out["role"] != "none" || out["redisConfigured"] != false {
		t.Fatalf("status: %v", out)
	}
	if out["leader"] != s.procID {
		t.Fatalf("leader should be self: %v", out["leader"])
	}
	haReplayState(t, s, out)
	if s.haIsPostgres() {
		if _, ok := out["replication"].([]any); !ok {
			t.Fatalf("replication on PostgreSQL must be a list: %v", out["replication"])
		}
	} else if out["replication"] != nil {
		t.Fatalf("replication must be null on SQLite: %v", out["replication"])
	}
	found := false
	for _, m := range out["members"].([]any) {
		if m.(map[string]any)["id"] == "m1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("members missing m1: %v", out["members"])
	}
	// The role now lives in this instance's own env file (POLARIS_HA_ROLE),
	// not in shared settings: the primary and the standby read the same
	// settings table, so a per-instance value cannot live there.
	s.cfg.HARole = "primary"
	_, out = c.do("GET", "/ha/status", nil)
	if out["role"] != "primary" {
		t.Fatalf("role after setting: %v", out["role"])
	}
	// dbSizeBytes is the database size on PostgreSQL (pg_database_size) and
	// null on SQLite.
	if s.haIsPostgres() {
		if _, ok := out["dbSizeBytes"].(float64); !ok {
			t.Fatalf("db size on PostgreSQL must be a number: %v", out["dbSizeBytes"])
		}
	} else if out["dbSizeBytes"] != nil {
		t.Fatalf("db size must be null on SQLite: %v", out["dbSizeBytes"])
	}
}

// TestHATokenRequiresSudo: an admin who has not re-verified (no sudo) gets
// 403 from the token endpoint.
func TestHATokenRequiresSudo(t *testing.T) {
	s, _, c := newAdminClient(t)
	h, _ := bcrypt.GenerateFromPassword([]byte("pw2"), bcrypt.MinCost)
	s.st.DB.Create(&store.Admin{ID: "a2", Username: "second", PasswordHash: string(h)})
	plain := &apiClient{t: t, base: c.base}
	code, out := plain.do("POST", "/auth/login", map[string]string{"username": "second", "password": "pw2"})
	if code != 200 {
		t.Fatalf("login %d %v", code, out)
	}
	plain.tok = out["token"].(string)
	code, out = plain.do("POST", "/ha/token", nil)
	if code != http.StatusForbidden || out["sudoRequired"] != true {
		t.Fatalf("non-sudo issue token: %d %v", code, out)
	}
}

// TestHAFailoverCheck is read-only: it reports local health, the database
// role and a static promote checklist, and performs no writes.
func TestHAFailoverCheck(t *testing.T) {
	s, _, c := newAdminClient(t)
	code, out := c.do("POST", "/ha/failover-check", nil)
	if code != 200 {
		t.Fatalf("failover-check %d %v", code, out)
	}
	if out["healthy"] != true || out["role"] != "none" {
		t.Fatalf("failover-check: %v", out)
	}
	haReplayState(t, s, out)
	if steps, ok := out["steps"].([]any); !ok || len(steps) == 0 {
		t.Fatalf("failover-check steps: %v", out["steps"])
	}
}

// TestHADeletePeer removes a peer record.
func TestHADeletePeer(t *testing.T) {
	s, _, c := newAdminClient(t)
	now := time.Now().UTC()
	s.st.DB.Create(&store.HAPeer{WGIP: "10.8.0.2", Pubkey: strings.Repeat("B", 44),
		Endpoint: "45.78.33.200", Role: "secondary", CreatedAt: now})
	code, _ := c.do("DELETE", "/ha/peers/10.8.0.2", nil)
	if code != http.StatusNoContent {
		t.Fatalf("delete peer: %d", code)
	}
	var n int64
	s.st.DB.Model(&store.HAPeer{}).Count(&n)
	if n != 0 {
		t.Fatalf("peer not deleted: %d", n)
	}
}

// TestHATokenCLI mints through the operator CLI: the token is stored hashed
// only, and minting again voids the unused one.
func TestHATokenCLI(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{DataDir: dir, SecretKey: "x"}
	cfg.DB.DSN = filepath.Join(dir, "cli.db")
	first, err := HAToken(cfg, "cli")
	if err != nil || first == "" {
		t.Fatalf("ha-token: %v", err)
	}
	second, err := HAToken(cfg, "cli")
	if err != nil || second == "" || second == first {
		t.Fatalf("ha-token again: %v %q", err, second)
	}
	box, err := secret.NewBoxSet("x", "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DB.DSN, box, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int64
	st.DB.Model(&store.HAJoinToken{}).Where("used_at IS NULL").Count(&n)
	if n != 1 {
		t.Fatalf("unused tokens: %d", n)
	}
	var row store.HAJoinToken
	if err := st.DB.First(&row, "used_at IS NULL").Error; err != nil {
		t.Fatal(err)
	}
	if row.TokenHash != hashToken(second) || row.TokenHash == second {
		t.Fatalf("stored token is not the hash of the minted one")
	}
	if time.Until(row.ExpiresAt) > 10*time.Minute || time.Until(row.ExpiresAt) < 9*time.Minute {
		t.Fatalf("expiry not ~10m: %v", row.ExpiresAt)
	}
}

// TestHAJoinRateLimited hammers the token endpoints: the first 10 attempts
// in a minute pass, the 11th is rejected with 429. The shared-state clock
// is frozen for the whole test: both limiter backends refill or reset
// with wall-clock time (token bucket refill in memory, fixed minute
// window in Redis), so hammering at uncontrolled speed used to race the
// refill whenever CI ran slowly and the 11th attempt slipped through.
func TestHAJoinRateLimited(t *testing.T) {
	s, _, c := newAdminClient(t)
	frozen := time.Unix(1700000000, 0)
	if cs, ok := s.shared.(interface{ setNowFunc(func() time.Time) }); ok {
		cs.setNowFunc(func() time.Time { return frozen })
	} else {
		t.Fatalf("shared state %T has no injectable clock", s.shared)
	}
	anon := &apiClient{t: t, base: c.base}
	_, out := c.do("POST", "/ha/token", nil)
	anon.tok = out["token"].(string)
	// The limiter counts in fixed wall-clock minute buckets
	// (sharedstate.allow keys on Unix()/60): if the loop below starts
	// near a bucket boundary, the count resets mid-loop and the 11th
	// attempt passes. Wait for a bucket with ample room left.
	if remain := 60 - time.Now().Unix()%60; remain < 20 {
		time.Sleep(time.Duration(remain+1) * time.Second)
	}
	for i := 0; i < 10; i++ {
		if code, _ := anon.do("GET", "/ha/join-config", nil); code != 200 {
			t.Fatalf("attempt %d: %d", i+1, code)
		}
	}
	if code, _ := anon.do("GET", "/ha/join-config", nil); code != http.StatusTooManyRequests {
		t.Fatalf("11th attempt: %d, want 429", code)
	}
}

// TestHAFailoverCheckPrimaryProbe points PublicURL at a local server and at
// a dead port: the probe reports reachable/unreachable without failing the
// check.
func TestHAFailoverCheckPrimaryProbe(t *testing.T) {
	s, _, c := newAdminClient(t)
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/info" {
			t.Errorf("probe hit unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"test"}`))
	}))
	t.Cleanup(probe.Close)
	s.cfg.PublicURL = probe.URL
	if code, out := c.do("POST", "/ha/failover-check", nil); code != 200 {
		t.Fatalf("failover-check %d %v", code, out)
	} else if out["primaryReachable"] != true || out["primaryStatus"] != float64(200) {
		t.Fatalf("reachable probe: %v", out)
	}
	s.cfg.PublicURL = "http://127.0.0.1:1"
	if code, out := c.do("POST", "/ha/failover-check", nil); code != 200 {
		t.Fatalf("failover-check %d %v", code, out)
	} else if out["primaryReachable"] != false || out["primaryStatus"] != nil {
		t.Fatalf("unreachable probe: %v", out)
	}
}

// TestHASyncReplicationRequiresStreamingStandby: enabling synchronous
// replication without a standby that is streaming right now must be
// refused, not turned into a wildcard. A synchronous_standby_names that
// names nothing connected makes PostgreSQL wait for a confirmation that
// never arrives, blocking every write. The gate reads the live
// replication connections, so a registered ha_peers row is neither
// required nor sufficient on its own.
func TestHASyncReplicationRequiresStreamingStandby(t *testing.T) {
	s, _, c := newAdminClient(t)
	s.cfg.HARole = "primary"
	code, out := c.do("POST", "/ha/sync-replication", map[string]any{"enabled": true})
	if !s.haIsPostgres() {
		// SQLite has no replication; the endpoint says so instead of
		// pretending to configure it.
		if code != http.StatusBadRequest {
			t.Fatalf("sync replication on SQLite: %d %v", code, out)
		}
		return
	}
	if code != http.StatusBadRequest {
		t.Fatalf("enable without a streaming standby must be refused: %d %v", code, out)
	}
	var n int64
	s.st.DB.Model(&store.HAPeer{}).Count(&n)
	if n != 0 {
		t.Fatalf("a refused request must not create a peer: %d", n)
	}
}

// TestBuildSyncStandbyNames pins the value written by enabling: the
// application_name each standby actually connected with (a hand-built
// Debian standby is "17/main", not the installer's name), quoted per the
// synchronous_standby_names grammar, and "" — refuse — when nothing is
// streaming.
func TestBuildSyncStandbyNames(t *testing.T) {
	streaming := func(name string) haReplica {
		return haReplica{AppName: name, State: "streaming", SyncState: "async"}
	}
	cases := []struct {
		name string
		in   []haReplica
		want string
	}{
		{"no connections", nil, ""},
		{"empty list", []haReplica{}, ""},
		{"debian default name", []haReplica{streaming("17/main")}, `FIRST 1 ("17/main")`},
		{"installer name", []haReplica{streaming("polaris_standby")}, `FIRST 1 ("polaris_standby")`},
		{"not streaming yet", []haReplica{{AppName: "17/main", State: "catchup"}}, ""},
		{"empty application name", []haReplica{streaming("")}, ""},
		{"blank application name", []haReplica{streaming("  ")}, ""},
		{"only the streaming one counts", []haReplica{
			{AppName: "gone", State: "catchup"}, streaming("17/main"),
		}, `FIRST 1 ("17/main")`},
		{"duplicates collapse, order kept", []haReplica{
			streaming("b"), streaming("a"), streaming("b"),
		}, `FIRST 1 ("b","a")`},
		{"quote in name is doubled", []haReplica{streaming(`we"ird`)}, `FIRST 1 ("we""ird")`},
		{"space in name stays quoted", []haReplica{streaming("my standby")}, `FIRST 1 ("my standby")`},
	}
	for _, tc := range cases {
		if got := buildSyncStandbyNames(tc.in); got != tc.want {
			t.Errorf("%s: buildSyncStandbyNames = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestHASyncReplicationDisableClearsSetting: disabling always writes the
// empty string, whether or not a standby is streaming — the off path
// never consults the replication connections.
func TestHASyncReplicationDisableClearsSetting(t *testing.T) {
	s, _, c := newAdminClient(t)
	s.cfg.HARole = "primary"
	code, out := c.do("POST", "/ha/sync-replication", map[string]any{"enabled": false})
	if !s.haIsPostgres() {
		// Same pre-PostgreSQL refusal as enabling; nothing is written.
		if code != http.StatusBadRequest {
			t.Fatalf("sync replication on SQLite: %d %v", code, out)
		}
		return
	}
	if code != http.StatusOK {
		t.Fatalf("disable: %d %v", code, out)
	}
	if out["syncNames"] != "" {
		t.Fatalf("disable must report no sync names: %v", out)
	}
	var cur string
	if err := s.st.DB.Raw("SELECT COALESCE(current_setting('synchronous_standby_names', true), '')").Scan(&cur).Error; err != nil {
		t.Fatal(err)
	}
	if cur != "" {
		t.Fatalf("disable must clear synchronous_standby_names, got %q", cur)
	}
}

// TestHASyncReplicationPrimaryOnly: the standby does not configure the
// primary's GUC; the request is refused explicitly.
func TestHASyncReplicationPrimaryOnly(t *testing.T) {
	s, _, c := newAdminClient(t)
	s.cfg.HARole = "secondary"
	code, out := c.do("POST", "/ha/sync-replication", map[string]any{"enabled": true})
	if code != http.StatusBadRequest {
		t.Fatalf("secondary must not configure sync replication: %d %v", code, out)
	}
}

// TestHASyncReplicationSudo: turning synchronous replication on or off is a
// sensitive action, so it needs a fresh sudo like the other HA writes.
func TestHASyncReplicationSudo(t *testing.T) {
	s, _, c := newAdminClient(t)
	s.cfg.HARole = "primary"
	h, _ := bcrypt.GenerateFromPassword([]byte("pw3"), bcrypt.MinCost)
	s.st.DB.Create(&store.Admin{ID: "a3", Username: "third", PasswordHash: string(h)})
	plain := &apiClient{t: t, base: c.base}
	code, out := plain.do("POST", "/auth/login", map[string]string{"username": "third", "password": "pw3"})
	if code != 200 {
		t.Fatalf("login %d %v", code, out)
	}
	plain.tok = out["token"].(string)
	code, out = plain.do("POST", "/ha/sync-replication", map[string]any{"enabled": false})
	if code != http.StatusForbidden || out["sudoRequired"] != true {
		t.Fatalf("non-sudo sync replication: %d %v", code, out)
	}
}

// TestHAStatusReportsSyncState: the status call always reports both halves
// of the sync setting, so the page can tell "asynchronous" from "set but
// nothing is waiting for an ack" instead of showing a bare checkbox.
func TestHAStatusReportsSyncState(t *testing.T) {
	_, _, c := newAdminClient(t)
	code, out := c.do("GET", "/ha/status", nil)
	if code != 200 {
		t.Fatalf("status %d %v", code, out)
	}
	names, ok := out["syncNames"].(string)
	if !ok {
		t.Fatalf("syncNames missing: %v", out)
	}
	if _, ok := out["syncWaiting"].(bool); !ok {
		t.Fatalf("syncWaiting missing: %v", out)
	}
	// On SQLite there is no replication at all: both fields are zero, never
	// an error.
	if out["syncWaiting"] != false {
		t.Fatalf("syncWaiting must be false without PostgreSQL: %v", out)
	}
	_ = names
}
