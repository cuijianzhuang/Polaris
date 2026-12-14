package pki

import (
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func TestVPNCaIssueAndCRL(t *testing.T) {
	ca, err := NewVPNCa()
	if err != nil {
		t.Fatal(err)
	}
	certPEM, _, serial, err := ca.SignClientCert("alice", 825)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(certPEM)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Subject.CommonName != "alice" || len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("client cert = %+v", cert.Subject)
	}
	if err := cert.CheckSignatureFrom(ca.Cert); err != nil {
		t.Fatal(err)
	}
	srvPEM, _, _, err := ca.SignServerCert("jp.example.com", []string{"jp.example.com"}, nil, 825)
	if err != nil {
		t.Fatal(err)
	}
	block, _ = pem.Decode(srvPEM)
	srv, err := x509.ParseCertificate(block.Bytes)
	if err != nil || srv.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("server cert: %v %+v", err, srv)
	}
	crlPEM, err := ca.BuildCRL([]x509.RevocationListEntry{{SerialNumber: serial, RevocationTime: time.Now()}}, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	block, _ = pem.Decode(crlPEM)
	crl, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(crl.RevokedCertificateEntries) != 1 || crl.RevokedCertificateEntries[0].SerialNumber.Cmp(serial) != 0 {
		t.Fatalf("crl entries = %+v", crl.RevokedCertificateEntries)
	}
	_ = big.NewInt
}

func TestTLSCryptV2RoundTrip(t *testing.T) {
	server, err := TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}
	kc0, err := TLSCryptClientKeyMaterial()
	if err != nil {
		t.Fatal(err)
	}
	client, err := TLSCryptClientKey(server, kc0)
	if err != nil {
		t.Fatal(err)
	}
	kc, err := UnwrapTLSCryptClientKey(server, client)
	if err != nil {
		t.Fatal(err)
	}
	if string(kc) != string(kc0) {
		t.Fatal("unwrapped Kc does not match the generated material")
	}
	other, _ := TLSCryptServerKey()
	if _, err := UnwrapTLSCryptClientKey(other, client); err == nil {
		t.Fatal("unwrap with the wrong server key must fail")
	}
}
