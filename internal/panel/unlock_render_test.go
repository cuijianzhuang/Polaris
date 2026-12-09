package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/core/mihomo"
	"github.com/cuijianzhuang/polaris/internal/core/singbox"
	"github.com/cuijianzhuang/polaris/internal/core/xray"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// The injected unlock DNS server must survive rendering by all
// three policy-capable kernels (design D5 regression guard).
func TestUnlockDNSRenderKernels(t *testing.T) {
	s, _ := unlockFixture(t)
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "backend", BackendEnabled: true, DNSPort: 1053}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "consumer", ConsumerOf: "backend"}).Error; err != nil {
		t.Fatal(err)
	}
	dns := s.dnsSpecWithUnlock("consumer")
	if dns == nil {
		t.Fatal("nil dns")
	}
	spec := &model.NodeSpec{NodeID: "consumer", DNS: dns}
	sb := singbox.New(core.Options{Version: "1.13.5"})
	out, err := sb.Render(spec)
	if err != nil {
		t.Fatalf("singbox render: %v", err)
	}
	if !strings.Contains(string(out), "198.51.100.7") || !strings.Contains(string(out), "netflix.com") {
		t.Fatalf("singbox config missing unlock dns:\n%s", out)
	}
	mh := mihomo.New(core.Options{Version: "1.19.0"})
	out, err = mh.Render(spec)
	if err != nil {
		t.Fatalf("mihomo render: %v", err)
	}
	if !strings.Contains(string(out), "198.51.100.7") {
		t.Fatalf("mihomo config missing unlock dns:\n%s", out)
	}
	xr := xray.New(core.Options{Version: "26.3.27"})
	out, err = xr.Render(spec)
	if err != nil {
		t.Fatalf("xray render: %v", err)
	}
	if !strings.Contains(string(out), "198.51.100.7") {
		t.Fatalf("xray config missing unlock dns:\n%s", out)
	}
}
