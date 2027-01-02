package store

import (
	"path/filepath"
	"testing"
)

func insertUserRow(t *testing.T, st *Store, id, username, email string) {
	t.Helper()
	u := User{ID: id, Username: username, UUID: id + "-uuid", SubToken: id + "-token",
		Email: email, Status: "active", OnlineIPs: NewJSON([]string{})}
	if err := st.DB.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
}

// Open creates the LOWER(username) unique index; the database itself
// then rejects a case-variant duplicate, whatever write path asks.
func TestUsernameLowerIndexEnforced(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "u.db"), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exists, err := usernameLowerIndexExists(st.DB)
	if err != nil || !exists {
		t.Fatalf("index exists=%v err=%v", exists, err)
	}
	insertUserRow(t, st, "u1", "Alice", "")
	dup := User{ID: "u2", Username: "alice", UUID: "u2-uuid", SubToken: "u2-token",
		Status: "active", OnlineIPs: NewJSON([]string{})}
	if err := st.DB.Create(&dup).Error; !IsDuplicate(err) {
		t.Fatalf("case-variant create err = %v, want duplicate", err)
	}
	// Renaming the same row to another casing stays legal.
	if err := st.DB.Model(&User{}).Where("id = ?", "u1").Update("username", "ALICE").Error; err != nil {
		t.Fatalf("own re-case: %v", err)
	}
}

// A database that already holds case-duplicates starts fine without
// the index (warned, not failed), and gets it on the first ensure
// after the duplicates are cleaned up.
func TestUsernameLowerIndexSkipsCaseDuplicates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dup.db")
	st, err := Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the legacy state: no index, both casings present.
	if err := DropUsernameLowerIndex(st.DB); err != nil {
		t.Fatal(err)
	}
	insertUserRow(t, st, "u1", "Alice", "")
	insertUserRow(t, st, "u2", "alice", "")
	st.Close()

	st, err = Open(p, nil, false)
	if err != nil {
		t.Fatalf("Open with case-duplicates failed: %v", err)
	}
	defer st.Close()
	if exists, _ := usernameLowerIndexExists(st.DB); exists {
		t.Fatal("index created over case-duplicates")
	}
	dupes, err := EnsureUsernameLowerIndex(st.DB)
	if err != nil || len(dupes) != 1 || dupes[0] != "alice" {
		t.Fatalf("dupes=%v err=%v", dupes, err)
	}
	// Clean up and ensure again: now the index lands.
	if err := st.DB.Delete(&User{}, "id = ?", "u2").Error; err != nil {
		t.Fatal(err)
	}
	dupes, err = EnsureUsernameLowerIndex(st.DB)
	if err != nil || len(dupes) != 0 {
		t.Fatalf("after cleanup dupes=%v err=%v", dupes, err)
	}
	if exists, _ := usernameLowerIndexExists(st.DB); !exists {
		t.Fatal("index not created after cleanup")
	}
}

// Migration 6 grandfathers addresses stored before email_verified
// existed, so upgrading never locks e-mail sign-in out.
func TestEmailVerifiedGrandfatherMigration(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	st, err := Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	// Roll the database back to its pre-column shape.
	for _, stmt := range []string{
		"ALTER TABLE users DROP COLUMN email_verified",
		"DELETE FROM schema_migrations WHERE version = 6",
		"DELETE FROM schema_stamp",
		`INSERT INTO users (id, username, uuid, sub_token, email, status)
		 VALUES ('u1', 'legacy', 'u1-uuid', 'u1-token', 'legacy@example.com', 'active'),
		        ('u2', 'nomail', 'u2-uuid', 'u2-token', '', 'active')`,
	} {
		if err := st.DB.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	st.Close()

	st, err = Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var legacy, nomail User
	if err := st.DB.First(&legacy, "id = ?", "u1").Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.First(&nomail, "id = ?", "u2").Error; err != nil {
		t.Fatal(err)
	}
	if !legacy.EmailVerified {
		t.Fatal("pre-existing address not grandfathered verified")
	}
	if nomail.EmailVerified {
		t.Fatal("empty address marked verified")
	}
}
