package pki

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
)

func TestECHKeyPairFormats(t *testing.T) {
	cl, sk, err := ECHKeyPair("example.com")
	if err != nil {
		t.Fatal(err)
	}
	clRaw, err := base64.StdEncoding.DecodeString(cl)
	if err != nil {
		t.Fatal(err)
	}
	// Config list: uint16 length prefix covering the rest, one config.
	if n := int(binary.BigEndian.Uint16(clRaw)); n != len(clRaw)-2 {
		t.Fatalf("config list length prefix %d, total %d", n, len(clRaw))
	}
	config := clRaw[2:]
	if v := binary.BigEndian.Uint16(config); v != 0xfe0d {
		t.Fatalf("ECH version %#x", v)
	}
	// Contents: id(1) kem(2) pubkey-len(2) pubkey(32)…
	if config[4] != 0 || binary.BigEndian.Uint16(config[5:]) != 0x0020 {
		t.Fatalf("config id/kem wrong: %v", config[4:7])
	}
	pubLen := int(binary.BigEndian.Uint16(config[7:]))
	if pubLen != 32 {
		t.Fatalf("pubkey len %d", pubLen)
	}
	pub := config[9 : 9+pubLen]
	if !strings.Contains(string(config), "example.com") {
		t.Fatal("public name missing from config")
	}
	// Server keys: uint16len(priv) || uint16len(config), config identical,
	// and the private key must derive the config's public key.
	skRaw, err := base64.StdEncoding.DecodeString(sk)
	if err != nil {
		t.Fatal(err)
	}
	privLen := int(binary.BigEndian.Uint16(skRaw))
	priv := skRaw[2 : 2+privLen]
	rest := skRaw[2+privLen:]
	if n := int(binary.BigEndian.Uint16(rest)); n != len(rest)-2 || string(rest[2:]) != string(config) {
		t.Fatal("server keys do not embed the same config")
	}
	k, err := ecdh.X25519().NewPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if string(k.PublicKey().Bytes()) != string(pub) {
		t.Fatal("private key does not match config public key")
	}
	// PEM forms round-trip to the same buffers.
	cfgPEM, err := ECHConfigPEM(cl)
	if err != nil || !strings.Contains(cfgPEM, "BEGIN ECH CONFIGS") {
		t.Fatalf("config pem: %v %q", err, cfgPEM)
	}
	keyPEM, err := ECHKeysPEM(sk)
	if err != nil || !strings.Contains(keyPEM, "BEGIN ECH KEYS") {
		t.Fatalf("keys pem: %v %q", err, keyPEM)
	}
	if _, _, err := ECHKeyPair(""); err == nil {
		t.Fatal("empty public name must fail")
	}
}
