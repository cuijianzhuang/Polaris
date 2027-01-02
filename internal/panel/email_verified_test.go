package panel

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// The optional address in password registration is unverified: it
// locates nothing (no login code, no reset), and the mailbox owner
// registering by e-mail claims the address, clearing the claim. The
// squatter keeps their account and password sign-in throughout.
func TestUnverifiedEmailDoesNotLocateAndOwnerClaims(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	m := useMail(t, s)
	s.mailCodeLimit = &sharedLimiter{s: s.shared, name: "mailcode-test", perMinute: 600000}
	for k, v := range map[string]string{
		"portal_enabled": "true", "portal_email_register": "true", "register_password": "true",
	} {
		s.st.SetSetting(k, v)
	}
	squatter, err := s.registerByPassword("squatter", "squat-pass-1", "owner@example.com", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if squatter.EmailVerified {
		t.Fatal("password-registration address verified")
	}
	if n := verifiedEmailCount(s.st.DB, "owner@example.com"); n != 0 {
		t.Fatalf("verified count %d", n)
	}
	if _, err := userByVerifiedEmail(s.st.DB, "owner@example.com"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("lookup err %v", err)
	}
	if _, err := s.setPasswordForEmail("owner@example.com", "x"); err == nil {
		t.Fatal("reset located an unverified address")
	}
	// No login code is mailed for the unverified claim.
	b := newShopClient(t, srv.URL)
	if st, body := b.req("POST", portalPath+"/email/code", map[string]any{"email": "owner@example.com", "purpose": "login"}, true); st != 200 {
		t.Fatalf("login code request %d %s", st, body)
	}
	if n := len(m.To("owner@example.com")); n != 0 {
		t.Fatalf("login code mailed to unverified claim (%d)", n)
	}
	s.eph.take(mailKey("signin", "owner@example.com"), new(mailCode))

	// The owner registers by e-mail: created verified, claim cleared.
	b.req("POST", portalPath+"/email/code", map[string]any{"email": "owner@example.com", "purpose": "register"}, true)
	code := lastCode(t, m, "owner@example.com", 1)
	if st, body := b.req("POST", portalPath+"/email/verify", map[string]any{
		"email": "owner@example.com", "code": code, "purpose": "register", "username": "owner",
	}, true); st != 200 || !strings.Contains(body, `"created":true`) {
		t.Fatalf("owner register %d %s", st, body)
	}
	var owner, squatAfter store.User
	s.st.DB.First(&owner, "username = ?", "owner")
	s.st.DB.First(&squatAfter, "id = ?", squatter.ID)
	if !owner.EmailVerified || owner.Email != "owner@example.com" {
		t.Fatalf("owner %+v", owner)
	}
	if squatAfter.Email != "" || squatAfter.EmailVerified {
		t.Fatalf("unverified claim not cleared: %+v", squatAfter)
	}
	if u, _ := s.verifyUserPassword("squatter", "squat-pass-1"); u == nil {
		t.Fatal("squatter lost password sign-in")
	}
	// A verified holder now blocks another mail registration.
	if _, err := s.registerByMail("owner@example.com", "owner2", "10.0.0.2"); err == nil ||
		!strings.Contains(err.Error(), "已经注册") {
		t.Fatalf("second mail register err %v", err)
	}
}

// Two verified holders (grandfathered legacy duplicates) fail closed
// instead of an arbitrary pick.
func TestVerifiedEmailAmbiguousFailsClosed(t *testing.T) {
	s, _, _ := newAdminClient(t)
	for _, id := range []string{"amb-a", "amb-b"} {
		u := newUser(&userReq{Username: id})
		u.Email, u.EmailVerified = "both@example.com", true
		if err := s.st.DB.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := userByVerifiedEmail(s.st.DB, "both@example.com"); !errors.Is(err, errEmailAmbiguous) {
		t.Fatalf("lookup err %v", err)
	}
	if _, err := s.setPasswordForEmail("both@example.com", "x"); err == nil {
		t.Fatal("reset picked one of several verified holders")
	}
}

// Binding an address held only unverified claims it; the other
// account's claim is cleared, no merge is attempted.
func TestBindClaimsUnverifiedEmail(t *testing.T) {
	s, _, _ := newAdminClient(t)
	claimant := newUser(&userReq{Username: "claimant"})
	claimant.Email = "shared@example.com" // unverified
	s.st.DB.Create(&claimant)
	current := newUser(&userReq{Username: "binder"})
	s.st.DB.Create(&current)

	var plan accountBindingPlan
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		plan, err = planVerifiedMailBinding(tx, current, "shared@example.com")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Retire.ID != "" || !plan.Keep.EmailVerified || plan.Keep.Email != "shared@example.com" {
		t.Fatalf("plan %+v", plan)
	}
	var after store.User
	s.st.DB.First(&after, "id = ?", claimant.ID)
	if after.Email != "" {
		t.Fatalf("claim not cleared: %+v", after)
	}
}

// Case-variant usernames are refused at registration (application
// check, with the LOWER(username) index behind it).
func TestRegisterCaseVariantUsernameRefused(t *testing.T) {
	s, _, _ := newAdminClient(t)
	s.st.SetSetting("register_password", "true")
	if _, err := s.registerByPassword("CaseName", "case-pass-1", "", "10.0.0.3"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.registerByPassword("casename", "case-pass-2", "", "10.0.0.4"); err == nil ||
		!strings.Contains(err.Error(), "已被注册") {
		t.Fatalf("case-variant register err %v", err)
	}
}

// Admin-assigned addresses are verified; re-saving the same address
// in the edit form keeps its state, assigning a new one verifies it.
func TestAdminAssignedEmailVerified(t *testing.T) {
	s, _, admin := newAdminClient(t)
	code, out := admin.do("POST", "/users", map[string]any{
		"username": "assigned", "email": "assigned@example.com",
	})
	if code != 200 && code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	var u store.User
	s.st.DB.First(&u, "username = ?", "assigned")
	if !u.EmailVerified {
		t.Fatal("admin-assigned address not verified")
	}

	pending := newUser(&userReq{Username: "pending"})
	pending.Email = "pending@example.com" // unverified claim
	s.st.DB.Create(&pending)
	if code, out := admin.do("PUT", "/users/"+pending.ID, map[string]any{
		"username": "pending", "email": "pending@example.com", "remark": "备注",
	}); code != 200 {
		t.Fatalf("edit same email %d %v", code, out)
	}
	s.st.DB.First(&pending, "id = ?", pending.ID)
	if pending.EmailVerified {
		t.Fatal("re-saving the same address verified it")
	}
	if code, out := admin.do("PUT", "/users/"+pending.ID, map[string]any{
		"username": "pending", "email": "pending2@example.com",
	}); code != 200 {
		t.Fatalf("edit new email %d %v", code, out)
	}
	s.st.DB.First(&pending, "id = ?", pending.ID)
	if pending.Email != "pending2@example.com" || !pending.EmailVerified {
		t.Fatalf("admin-reassigned address %+v", pending)
	}
}
