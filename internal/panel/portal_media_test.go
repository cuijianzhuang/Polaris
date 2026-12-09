package panel

import (
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

func TestPortalNodeDetailsMedia(t *testing.T) {
	s := newTestServer(t)
	if err := s.st.DB.Create(&store.Node{ID: "n", Name: "test", Status: "online"}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	v6 := store.NodeMediaCheck{NodeID: "n", Family: "v6", CheckedAt: now}
	v6.Services.V = map[string]model.MediaServiceResult{"netflix": {Status: model.MediaStatusPartial, Region: "JP"}}
	if err := s.st.DB.Create(&v6).Error; err != nil {
		t.Fatal(err)
	}
	v4 := store.NodeMediaCheck{NodeID: "n", Family: "v4", ExitIP: "203.0.113.7", CheckedAt: now}
	v4.Services.V = map[string]model.MediaServiceResult{
		"netflix": {Status: model.MediaStatusFull, Region: "JP"},
		"tiktok":  {Status: model.MediaStatusBlocked},
	}
	if err := s.st.DB.Create(&v4).Error; err != nil {
		t.Fatal(err)
	}
	n := sub.Node{Name: "Test", Server: "example.com", Port: 443, Protocol: model.ProtoVLESS, UUID: "6f1d3c1c-7a0e-4a9f-9a52-6b8f6e4f1a01", PanelNodeID: "n", PanelInboundID: "in"}

	var info sub.Info
	if err := s.portalNodeDetails(&info, []sub.Node{n}); err != nil {
		t.Fatal(err)
	}
	if len(info.Links) != 1 {
		t.Fatalf("links %+v", info.Links)
	}
	link := info.Links[0]
	// IPv4 wins over IPv6, services in canonical order.
	if len(link.Media) != 2 || link.Media[0].Short != "NF" || link.Media[0].Status != model.MediaStatusFull || link.Media[0].Region != "JP" || link.Media[1].Short != "TT" || link.Media[1].Status != model.MediaStatusBlocked {
		t.Fatalf("media badges %+v", link.Media)
	}
	if !strings.Contains(link.MediaText, "Netflix：全解锁 · JP") || !strings.Contains(link.MediaText, "（IPv4 出口）") || link.MediaAt == "" {
		t.Fatalf("media text %q at %q", link.MediaText, link.MediaAt)
	}

	// The portal display switch hides everything again.
	if err := s.st.SetSetting("media_check_portal", "false"); err != nil {
		t.Fatal(err)
	}
	var off sub.Info
	if err := s.portalNodeDetails(&off, []sub.Node{n}); err != nil {
		t.Fatal(err)
	}
	if len(off.Links) != 1 || len(off.Links[0].Media) != 0 || off.Links[0].MediaText != "" {
		t.Fatalf("switch off must hide media %+v", off.Links)
	}
}

func TestPageExtrasMedia(t *testing.T) {
	s := newTestServer(t)
	if err := s.st.DB.Create(&store.Node{ID: "n", Name: "test", Status: "online"}).Error; err != nil {
		t.Fatal(err)
	}
	row := store.NodeMediaCheck{NodeID: "n", Family: "v4", CheckedAt: time.Now().UTC()}
	row.Services.V = map[string]model.MediaServiceResult{"youtube": {Status: model.MediaStatusFull, Region: "US"}}
	if err := s.st.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	n := sub.Node{Name: "Test", Server: "example.com", Port: 443, Protocol: model.ProtoVLESS, UUID: "6f1d3c1c-7a0e-4a9f-9a52-6b8f6e4f1a01", PanelNodeID: "n", PanelInboundID: "in"}
	var info sub.Info
	s.pageExtras(&info, &store.User{ID: "u", Username: "alice"}, []sub.Node{n})
	if len(info.Links) != 1 || len(info.Links[0].Media) != 1 || info.Links[0].Media[0].Short != "YT" {
		t.Fatalf("pageExtras media %+v", info.Links)
	}
}
