package pki

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
)

// ECH (Encrypted Client Hello, RFC 9849) key material. One X25519 key
// pair backs every core's format — Xray, sing-box and mihomo all use
// the same wire layout (the cores' own generators agree byte for
// byte):
//
//	config list  = uint16len(ECHConfig)
//	server keys  = uint16len(private key) || uint16len(ECHConfig)
//
// ECHConfigList is the base64 (StdEncoding) config list: what Xray
// clients take as echConfigList, what share links carry as ech=, and
// what gets published in the DNS HTTPS record. ECHServerKeys is the
// base64 server-key buffer: Xray's echServerKeys verbatim; wrapped in
// an "ECH KEYS" PEM block it is sing-box's and mihomo's server key,
// and the config list wrapped in "ECH CONFIGS" is sing-box's client
// config.
func ECHKeyPair(publicName string) (configList, serverKeys string, err error) {
	if publicName == "" {
		return "", "", fmt.Errorf("ECH needs a public name (the TLS server name)")
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	config, err := marshalECHConfig(key.PublicKey().Bytes(), publicName)
	if err != nil {
		return "", "", err
	}
	cl := echLenPrefixed(config)
	sk := append(echLenPrefixed(key.Bytes()), echLenPrefixed(config)...)
	return base64.StdEncoding.EncodeToString(cl), base64.StdEncoding.EncodeToString(sk), nil
}

// marshalECHConfig builds one ECHConfig (version 0xfe0d, config id 0,
// DHKEM X25519/HKDF-SHA256, the three standard AEADs), matching
// sing-box's ECHKeygenDefault and Xray's generateECHKeySet.
func marshalECHConfig(pubKey []byte, publicName string) ([]byte, error) {
	var b []byte
	put16 := func(v uint16) { b = binary.BigEndian.AppendUint16(b, v) }
	put := func(p []byte) { b = append(b, p...) }
	putLP16 := func(p []byte) { put16(uint16(len(p))); put(p) }

	put16(0xfe0d) // ECH version
	// contents, uint16 length-prefixed
	var c []byte
	c = append(c, 0) // config id
	c = binary.BigEndian.AppendUint16(c, 0x0020)
	c = binary.BigEndian.AppendUint16(c, uint16(len(pubKey)))
	c = append(c, pubKey...)
	var suites []byte
	for _, aead := range []uint16{0x0001, 0x0002, 0x0003} {
		suites = binary.BigEndian.AppendUint16(suites, 0x0001) // KDF HKDF-SHA256
		suites = binary.BigEndian.AppendUint16(suites, aead)
	}
	c = binary.BigEndian.AppendUint16(c, uint16(len(suites)))
	c = append(c, suites...)
	c = append(c, 0) // maximum name length: no padding policy
	c = append(c, byte(len(publicName)))
	c = append(c, publicName...)
	c = binary.BigEndian.AppendUint16(c, 0) // extensions
	putLP16(c)
	return b, nil
}

func echLenPrefixed(p []byte) []byte {
	out := make([]byte, 2, len(p)+2)
	binary.BigEndian.PutUint16(out, uint16(len(p)))
	return append(out, p...)
}

// ECHConfigPEM renders a base64 config list in sing-box's client form.
func ECHConfigPEM(configList string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(configList)
	if err != nil {
		return "", fmt.Errorf("ECH config list: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "ECH CONFIGS", Bytes: raw})), nil
}

// ECHKeysPEM renders base64 server keys in sing-box's / mihomo's
// server form.
func ECHKeysPEM(serverKeys string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(serverKeys)
	if err != nil {
		return "", fmt.Errorf("ECH server keys: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "ECH KEYS", Bytes: raw})), nil
}
