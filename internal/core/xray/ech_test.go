package xray

import (
	"os"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/core/coretest"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
)

// TestRenderECH: a TLS inbound with ECH renders echServerKeys into
// tlsSettings; the capability gate refuses ECH on old cores.
func TestRenderECH(t *testing.T) {
	cl, sk, err := pki.ECHKeyPair("example.com")
	if err != nil {
		t.Fatal(err)
	}
	sec := coretest.TLS(t, "example.com")
	sec.ECH, sec.ECHConfigList, sec.ECHServerKeys = true, cl, sk
	in := coretest.Inbound(model.CoreXray, "vless-ech", 20445, model.ProtocolSpec{Type: model.ProtoVLESS},
		model.TransportSpec{Type: model.TransXHTTP, Path: "/xh"}, sec)
	a := New(core.Options{Version: "26.11.9", WorkDir: t.TempDir(), BinPath: os.Getenv("POLARIS_XRAY_BIN")})
	if err := a.Capabilities("26.11.9").SupportsInbound(&in); err != nil {
		t.Fatal(err)
	}
	if err := a.Capabilities("25.1.1").SupportsInbound(&in); err == nil {
		t.Fatal("old xray must refuse ECH")
	}
	cfg, err := a.Render(&model.NodeSpec{Inbounds: []model.Inbound{in}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg), `"echServerKeys": "`+sk+`"`) {
		t.Errorf("echServerKeys missing from render:\n%s", cfg)
	}
	if os.Getenv("POLARIS_XRAY_BIN") != "" {
		if err := a.Validate(cfg); err != nil {
			t.Fatalf("xray rejected config: %v\n%s", err, cfg)
		}
	}
}
