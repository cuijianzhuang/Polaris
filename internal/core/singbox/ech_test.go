package singbox

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core/coretest"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
)

func TestECHRender(t *testing.T) {
	cl, sk, err := pki.ECHKeyPair("example.com")
	if err != nil {
		t.Fatal(err)
	}
	sec := coretest.TLS(t, "example.com")
	sec.ECH, sec.ECHConfigList, sec.ECHServerKeys = true, cl, sk
	st, err := renderServerTLS(sec)
	if err != nil {
		t.Fatal(err)
	}
	ech, ok := st["ech"].(map[string]any)
	if !ok || ech["enabled"] != true {
		t.Fatalf("server ech missing: %v", st)
	}
	keys, _ := ech["key"].([]string)
	if len(keys) == 0 || !strings.HasPrefix(keys[0], "-----BEGIN ECH KEYS-----") {
		t.Fatalf("server ech key not PEM lines: %v", keys)
	}
	ct := renderClientTLS(&model.ClientTLS{Type: model.SecTLS, ServerName: "example.com", ECHConfigList: cl})
	cech, ok := ct["ech"].(map[string]any)
	if !ok || cech["enabled"] != true {
		t.Fatalf("client ech missing: %v", ct)
	}
	cfgLines, _ := cech["config"].([]string)
	if len(cfgLines) == 0 || !strings.HasPrefix(cfgLines[0], "-----BEGIN ECH CONFIGS-----") {
		t.Fatalf("client ech config not PEM lines: %v", cfgLines)
	}
}
