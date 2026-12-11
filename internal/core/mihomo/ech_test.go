package mihomo

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core/coretest"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
)

func TestECHListenerRender(t *testing.T) {
	cl, sk, err := pki.ECHKeyPair("example.com")
	if err != nil {
		t.Fatal(err)
	}
	sec := coretest.TLS(t, "example.com")
	sec.ECH, sec.ECHConfigList, sec.ECHServerKeys = true, cl, sk
	in := coretest.Inbound(model.CoreMihomo, "vless-ech", 20446, model.ProtocolSpec{Type: model.ProtoVLESS, Decryption: "mlkem768x25519plus.native.600s.AAAA"},
		model.TransportSpec{Type: model.TransXHTTP, Path: "/xh"}, sec)
	l, err := renderListener(in)
	if err != nil {
		t.Fatal(err)
	}
	ek, _ := l["ech-key"].(string)
	if !strings.Contains(ek, "-----BEGIN ECH KEYS-----") {
		t.Fatalf("ech-key missing/not PEM: %v", l["ech-key"])
	}
	if l["decryption"] == "" {
		t.Fatal("vless decryption not rendered")
	}
	a := &Adapter{}
	if err := a.Capabilities("1.19.34").SupportsInbound(&in); err != nil {
		t.Fatal(err)
	}
	if err := a.Capabilities("1.19.15").SupportsInbound(&in); err == nil {
		t.Fatal("mihomo 1.19.15 must refuse ECH/VLESS encryption listeners")
	}
}
