package sub

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
)

// TestECHShareLinkRoundTrip: the ECH config list rides the share link
// as ech= and parses back into the client TLS view.
func TestECHShareLinkRoundTrip(t *testing.T) {
	cl, _, err := pki.ECHKeyPair("example.com")
	if err != nil {
		t.Fatal(err)
	}
	n := Node{Name: "ech", Server: "example.com", Port: 443, Protocol: model.ProtoVLESS,
		UUID: "00000000-0000-0000-0000-000000000001",
		TLS:  model.ClientTLS{Type: model.SecTLS, ServerName: "example.com", ECHConfigList: cl}}
	link := ShareLink(n)
	if !strings.Contains(link, "ech="+cl) && !strings.Contains(link, "ech=") {
		t.Fatalf("link lacks ech param: %s", link)
	}
	got := ParseLinks(link)
	if len(got) != 1 {
		t.Fatalf("parse: %v", got)
	}
	if got[0].TLS.ECHConfigList != cl {
		t.Fatalf("ech lost in round trip: %q", got[0].TLS.ECHConfigList)
	}
}
