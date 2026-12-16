package panel

import (
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// E-mail registration now takes the username from the form: a taken,
// reserved (any case) or malformed name is refused and creates
// nothing; the code is not spent on a bad name, so the same code
// still completes the registration under a good one.
func TestMailRegisterUsernameRules(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	m := useMail(t, s)
	s.mailCodeLimit = &sharedLimiter{s: s.shared, name: "mailcode-test", perMinute: 600000}
	for k, v := range map[string]string{"portal_enabled": "true", "portal_email_register": "true", "register_ip_daily": "0"} {
		s.st.SetSetting(k, v)
	}
	s.st.DB.Create(&store.User{ID: "u-taken", Username: "Taken", UUID: "u-taken-uuid", Status: "active", SubToken: "u-taken-token"})

	b := newShopClient(t, srv.URL)
	b.req("POST", portalPath+"/email/code", map[string]any{"email": "kate@example.com", "purpose": "register"}, true)
	code := lastCode(t, m, "kate@example.com", 1)
	verify := func(name string) (int, string) {
		return b.req("POST", portalPath+"/email/verify", map[string]any{"email": "kate@example.com", "code": code, "purpose": "register", "username": name}, true)
	}
	// Format violations are refused before the code is checked.
	for _, bad := range []string{"", "ab", "has space", "-dash", "dot."} {
		if st, body := verify(bad); st != 400 {
			t.Fatalf("bad username %q: %d %s", bad, st, body)
		}
	}
	// The code survived the format refusals; a reserved name (any
	// case) is refused at creation, as is a taken one — and the code
	// is spent by that first real check, so fetch a fresh one.
	if st, body := verify("Admin"); st != 400 || !strings.Contains(body, "不可用") {
		t.Fatalf("reserved username: %d %s", st, body)
	}
	b.req("POST", portalPath+"/email/code", map[string]any{"email": "kate@example.com", "purpose": "register"}, true)
	code = lastCode(t, m, "kate@example.com", 2)
	if st, body := verify("TAKEN"); st != 400 || !strings.Contains(body, "已被注册") {
		t.Fatalf("taken username: %d %s", st, body)
	}
	var n int64
	s.st.DB.Model(&store.User{}).Where("email = ?", "kate@example.com").Count(&n)
	if n != 0 {
		t.Fatalf("refused registrations created %d accounts", n)
	}
	b.req("POST", portalPath+"/email/code", map[string]any{"email": "kate@example.com", "purpose": "register"}, true)
	code = lastCode(t, m, "kate@example.com", 3)
	if st, body := verify("kate"); st != 200 || !strings.Contains(body, `"created":true`) {
		t.Fatalf("good username: %d %s", st, body)
	}
	var u store.User
	if err := s.st.DB.First(&u, "email = ?", "kate@example.com").Error; err != nil || u.Username != "kate" {
		t.Fatalf("registered user: %v %+v", err, u)
	}
}

// A pending registration is bound to the face that started it and
// dies with its ticket: an unknown or replayed ticket is refused as
// expired, and a portal ticket cannot be redeemed on the panel face.
func TestRegisterConfirmTicketRules(t *testing.T) {
	s, admin, _ := memberSetup(t, true)
	s.st.SetSetting("portal_enabled", "true")
	anon := &apiClient{t: t, base: admin.base}
	if code, out := anon.do("POST", "/auth/register/confirm", map[string]any{"ticket": "no-such-ticket", "username": "validname"}); code != 400 || !strings.Contains(out["error"].(string), "超时") {
		t.Fatalf("unknown ticket: %d %v", code, out)
	}

	key, err := s.startPendingRegistration(&pendingRegistration{Via: "github", Target: "portal", GitHubID: 31337, GitHubLogin: "octocat"})
	if err != nil {
		t.Fatal(err)
	}
	// Wrong face: the panel endpoint refuses a portal ticket (and
	// does not consume it).
	if code, out := anon.do("POST", "/auth/register/confirm", map[string]any{"ticket": key, "username": "octocat"}); code != 400 {
		t.Fatalf("portal ticket on panel face: %d %v", code, out)
	}
	b := newShopClient(t, portalBaseOf(s, admin))
	if st, body := b.req("POST", portalPath+"/register/confirm", map[string]any{"ticket": key, "username": "octocat"}, true); st != 200 {
		t.Fatalf("portal confirm: %d %s", st, body)
	}
	var u store.User
	if err := s.st.DB.First(&u, "git_hub_id = ?", 31337).Error; err != nil || u.Username != "octocat" {
		t.Fatalf("confirmed user: %v %+v", err, u)
	}
	// Replay: the ticket is gone.
	if st, body := b.req("POST", portalPath+"/register/confirm", map[string]any{"ticket": key, "username": "octocat"}, true); st != 400 || !strings.Contains(body, "超时") {
		t.Fatalf("replayed ticket: %d %s", st, body)
	}
}

// Self-service rename follows the registration rules for everyone:
// admin-created accounts may rename, reserved words and admin names
// are refused in any case, collisions are case-insensitive, and the
// 7-day cooldown still applies.
func TestRenameRulesUnified(t *testing.T) {
	s, _, _ := newAdminClient(t) // admin "root" exists
	mk := func(id, name string, self bool) *store.User {
		u := &store.User{ID: id, Username: name, UUID: id + "-uuid", Status: "active", SubToken: id + "-token", SelfService: self}
		if err := s.st.DB.Create(u).Error; err != nil {
			t.Fatal(err)
		}
		return u
	}
	adminMade := mk("u-adm", "adm-made", false)
	other := mk("u-other", "OtherName", true)

	if err := s.renameSelf(adminMade, "adm-renamed", "test"); err != nil {
		t.Fatalf("admin-created account rename: %v", err)
	}
	if adminMade.Username != "adm-renamed" {
		t.Fatalf("rename not applied: %q", adminMade.Username)
	}
	// Cooldown: an immediate second rename is refused.
	if err := s.renameSelf(adminMade, "adm-again", "test"); err == nil || !strings.Contains(err.Error(), "7 天内只能修改一次") {
		t.Fatalf("cooldown not enforced: %v", err)
	}
	for _, name := range []string{"Admin", "API", "root", "Root", "othername", "OTHERNAME"} {
		if err := s.renameSelf(other, name, "test"); err == nil {
			t.Fatalf("rename to %q accepted", name)
		}
	}
	if other.Username != "OtherName" {
		t.Fatalf("refused rename changed the name: %q", other.Username)
	}
	// Keeping one's own name in a different case is not a rename.
	if err := s.renameSelf(other, "othername", "test"); err == nil || !strings.Contains(err.Error(), "相同") {
		t.Fatalf("same-name rename: %v", err)
	}
	// A backdated cooldown lets a normal rename through.
	past := time.Now().Add(-8 * 24 * time.Hour)
	other.RenamedAt = &past
	if err := s.renameSelf(other, "other-new", "test"); err != nil {
		t.Fatalf("rename after cooldown: %v", err)
	}
}

// Admin user writes validate usernames too: create refuses reserved
// and colliding names (any case), an edit only re-validates when the
// name actually changes, and keeping the same name always works.
func TestAdminUserWriteUsernameRules(t *testing.T) {
	_, _, admin := newAdminClient(t)
	for _, name := range []string{"Admin", "root", "bad name", "ab"} {
		if code, out := admin.do("POST", "/users", map[string]any{"username": name}); code != 400 {
			t.Fatalf("create with username %q: %d %v", name, code, out)
		}
	}
	code, out := admin.do("POST", "/users", map[string]any{"username": "first-user"})
	if code != 200 && code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := out["id"].(string)
	if code, out := admin.do("POST", "/users", map[string]any{"username": "FIRST-USER"}); code != 400 {
		t.Fatalf("create with case-duplicate: %d %v", code, out)
	}
	// Editing other fields with the name untouched works.
	if code, out := admin.do("PUT", "/users/"+id, map[string]any{"username": "first-user", "remark": "备注"}); code != 200 {
		t.Fatalf("edit keeping name: %d %v", code, out)
	}
	// Renaming onto a reserved word or an admin's name is refused.
	for _, name := range []string{"Support", "ROOT"} {
		if code, out := admin.do("PUT", "/users/"+id, map[string]any{"username": name}); code != 400 {
			t.Fatalf("rename to %q: %d %v", name, code, out)
		}
	}
	// A rename to a free name works.
	if code, out := admin.do("PUT", "/users/"+id, map[string]any{"username": "renamed-user"}); code != 200 {
		t.Fatalf("rename to free name: %d %v", code, out)
	}
}
