package pki

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"time"

	"crypto/aes"
	"crypto/cipher"
)

// VPN CA and tls-crypt-v2 key material for the OpenVPN module (design
// openvpn-module D5/D10). The CA is RSA for the widest OpenVPN client
// compatibility; all issuance happens in the panel process, nodes
// only receive certificates and the CRL.

// VPNCa is the panel-wide OpenVPN certificate authority.
type VPNCa struct {
	Cert    *x509.Certificate
	Key     crypto.Signer
	CertPEM []byte
	KeyPEM  []byte
}

// NewVPNCa creates a fresh VPN CA (10-year validity per design §10).
func NewVPNCa() (*VPNCa, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "Polaris VPN CA", Organization: []string{"Polaris"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER := x509.MarshalPKCS1PrivateKey(key)
	return LoadVPNCa(pemEncode("CERTIFICATE", der), pemEncode("RSA PRIVATE KEY", keyDER))
}

// LoadVPNCa parses a VPN CA certificate and key from PEM.
func LoadVPNCa(certPEM, keyPEM []byte) (*VPNCa, error) {
	ca, err := LoadCA(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	return &VPNCa{Cert: ca.Cert, Key: ca.Key, CertPEM: ca.CertPEM, KeyPEM: ca.KeyPEM}, nil
}

// sign issues a certificate under the VPN CA and returns PEM cert+key
// and the serial number.
func (ca *VPNCa) sign(tpl *x509.Certificate) (certPEM, keyPEM []byte, serialNum *big.Int, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, nil, err
	}
	tpl.SerialNumber = serial()
	tpl.NotBefore = time.Now().Add(-time.Hour)
	tpl.BasicConstraintsValid = true
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return nil, nil, nil, err
	}
	return pemEncode("CERTIFICATE", der), pemEncode("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key)), tpl.SerialNumber, nil
}

// SignServerCert issues a per-inbound OpenVPN server certificate.
func (ca *VPNCa) SignServerCert(cn string, dnsNames []string, ips []net.IP, validDays int) (certPEM, keyPEM []byte, serialNum *big.Int, err error) {
	return ca.sign(&x509.Certificate{
		Subject:     pkix.Name{CommonName: cn},
		DNSNames:    dnsNames,
		IPAddresses: ips,
		NotAfter:    time.Now().Add(time.Duration(validDays) * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
}

// SignClientCert issues a per-user OpenVPN client certificate. The CN
// is the user's VPN username — it is the identity the management
// interface and the CRL both key on.
func (ca *VPNCa) SignClientCert(cn string, validDays int) (certPEM, keyPEM []byte, serialNum *big.Int, err error) {
	return ca.sign(&x509.Certificate{
		Subject:     pkix.Name{CommonName: cn},
		NotAfter:    time.Now().Add(time.Duration(validDays) * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
}

// BuildCRL renders the revocation list for the given entries.
func (ca *VPNCa) BuildCRL(revoked []x509.RevocationListEntry, next time.Duration) ([]byte, error) {
	num, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number:                    num,
		ThisUpdate:                time.Now().Add(-time.Minute),
		NextUpdate:                time.Now().Add(next),
		RevokedCertificateEntries: revoked,
	}, ca.Cert, ca.Key)
	if err != nil {
		return nil, err
	}
	return pemEncode("X509 CRL", der), nil
}

// --- tls-crypt-v2 keys (doc/tls-crypt-v2.txt in the OpenVPN tree) ---

// TLSCryptServerKey generates a tls-crypt-v2 server key: 128 random
// bytes (2×512-bit keys) in the OpenVPN PEM envelope.
func TLSCryptServerKey() ([]byte, error) {
	raw := make([]byte, 128)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "OpenVPN tls-crypt-v2 server key", Bytes: raw}), nil
}

func parseTLSCryptKey(pemBytes []byte, wantType string) ([]byte, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != wantType {
		return nil, fmt.Errorf("pki: not a %s", wantType)
	}
	return block.Bytes, nil
}

// TLSCryptClientKeyMaterial generates a fresh 2048-bit client key
// Kc. The panel stores Kc sealed per certificate and wraps it per
// inbound at .ovpn assembly time, so one certificate serves every
// inbound (each with its own server key).
func TLSCryptClientKeyMaterial() ([]byte, error) {
	kc := make([]byte, 256)
	if _, err := rand.Read(kc); err != nil {
		return nil, err
	}
	return kc, nil
}

// TLSCryptClientKey wraps Kc for one inbound's server key:
// WKc = T || AES-256-CTR(Ke, IV, Kc||metadata) || len with
// T = HMAC-SHA256(Ka, len || Kc || metadata) and IV = T[:16]. The
// metadata is the default TIMESTAMP record (0x01 + unix seconds).
// The result is the complete client key file (PEM envelope).
func TLSCryptClientKey(serverKeyPEM, kc []byte) ([]byte, error) {
	ks, err := parseTLSCryptKey(serverKeyPEM, "OpenVPN tls-crypt-v2 server key")
	if err != nil {
		return nil, err
	}
	if len(ks) != 128 {
		return nil, fmt.Errorf("pki: tls-crypt-v2 server key is %d bytes, want 128", len(ks))
	}
	if len(kc) != 256 {
		return nil, fmt.Errorf("pki: tls-crypt-v2 client key material is %d bytes, want 256", len(kc))
	}
	ke, ka := ks[:32], ks[64:96]
	metadata := make([]byte, 9)
	metadata[0] = 0x01
	binary.BigEndian.PutUint64(metadata[1:], uint64(time.Now().Unix()))
	plain := append(append([]byte(nil), kc...), metadata...)
	wkcLen := 32 + len(plain) + 2
	var lenBuf [2]byte
	binary.BigEndian.PutUint16(lenBuf[:], uint16(wkcLen))
	mac := hmac.New(sha256.New, ka)
	mac.Write(lenBuf[:])
	mac.Write(plain)
	t := mac.Sum(nil)
	block, err := aes.NewCipher(ke)
	if err != nil {
		return nil, err
	}
	ct := make([]byte, len(plain))
	cipher.NewCTR(block, t[:16]).XORKeyStream(ct, plain)
	wkc := append(append(append([]byte(nil), t...), ct...), lenBuf[:]...)
	full := append(append([]byte(nil), kc...), wkc...)
	return pem.EncodeToMemory(&pem.Block{Type: "OpenVPN tls-crypt-v2 client key", Bytes: full}), nil
}

// UnwrapTLSCryptClientKey verifies and unwraps a client key produced
// by TLSCryptClientKey, returning the embedded Kc. It exists for
// tests and for panel-side verification of stored keys.
func UnwrapTLSCryptClientKey(serverKeyPEM, clientKeyPEM []byte) ([]byte, error) {
	ks, err := parseTLSCryptKey(serverKeyPEM, "OpenVPN tls-crypt-v2 server key")
	if err != nil {
		return nil, err
	}
	raw, err := parseTLSCryptKey(clientKeyPEM, "OpenVPN tls-crypt-v2 client key")
	if err != nil {
		return nil, err
	}
	if len(raw) < 256+32+2 {
		return nil, fmt.Errorf("pki: client key too short")
	}
	kc, wkc := raw[:256], raw[256:]
	declared := int(binary.BigEndian.Uint16(wkc[len(wkc)-2:]))
	if declared != len(wkc) {
		return nil, fmt.Errorf("pki: WKc length field %d != %d", declared, len(wkc))
	}
	ke, ka := ks[:32], ks[64:96]
	t, ct := wkc[:32], wkc[32:len(wkc)-2]
	block, err := aes.NewCipher(ke)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ct))
	cipher.NewCTR(block, t[:16]).XORKeyStream(plain, ct)
	mac := hmac.New(sha256.New, ka)
	mac.Write(wkc[len(wkc)-2:])
	mac.Write(plain)
	if !hmac.Equal(mac.Sum(nil), t) {
		return nil, fmt.Errorf("pki: WKc authentication failed")
	}
	if string(plain[:256]) != string(kc) {
		return nil, fmt.Errorf("pki: unwrapped key does not match embedded Kc")
	}
	return kc, nil
}
