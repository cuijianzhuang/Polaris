package backupfmt

import (
	"bytes"
	"io"
	"testing"
)

func TestBackupEncryption(t *testing.T) {
	plain := bytes.Repeat([]byte("polaris backup "), 20000) // several chunks
	var buf bytes.Buffer
	w, err := EncryptWriter(&buf, "pw")
	if err != nil {
		t.Fatal(err)
	}
	w.Write(plain)
	w.Close()
	if bytes.Contains(buf.Bytes(), []byte("polaris backup")) {
		t.Fatal("plaintext visible")
	}
	r, err := DecryptReader(bytes.NewReader(buf.Bytes()), "pw")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("roundtrip: %v (%d bytes)", err, len(got))
	}
	r, _ = DecryptReader(bytes.NewReader(buf.Bytes()), "nope")
	if _, err := io.ReadAll(r); err == nil {
		t.Fatal("wrong passphrase decrypted")
	}
	r, _ = DecryptReader(bytes.NewReader(buf.Bytes()[:buf.Len()-100]), "pw") // truncated
	if _, err := io.ReadAll(r); err == nil {
		t.Fatal("truncated archive accepted")
	}
}

// Archives predating email_verified grandfather their addresses;
// newer archives keep the recorded value.
func TestRestoreUserEmailVerified(t *testing.T) {
	legacy := map[string]any{"email": "old@example.com"}
	restoreUserEmailVerified(legacy)
	if legacy["email_verified"] != true {
		t.Fatalf("legacy row %v", legacy)
	}
	none := map[string]any{"email": ""}
	restoreUserEmailVerified(none)
	if _, present := none["email_verified"]; present {
		t.Fatalf("empty address row %v", none)
	}
	recorded := map[string]any{"email": "new@example.com", "email_verified": false}
	restoreUserEmailVerified(recorded)
	if recorded["email_verified"] != false {
		t.Fatalf("recorded row %v", recorded)
	}
}
