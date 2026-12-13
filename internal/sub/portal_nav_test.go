package sub

import (
	"strings"
	"testing"
)

func asideBlock(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, "<aside")
	j := strings.Index(body, "</aside>")
	if i < 0 || j < 0 || j < i {
		t.Fatalf("no sidebar in page")
	}
	return body[i:j]
}

// The overview renders through RenderPage while the section pages go
// through RenderPortalSection; both must feed the shared sidebar the
// same feature URLs or entries vanish on one of them (the overview
// lost 我的节点 / 分享订阅 / 游戏加速 that way).
func TestRenderPageSidebarFeatureEntries(t *testing.T) {
	full, err := RenderPage(Info{
		Title: "T", Username: "alice", URL: "https://x/sub/abc", Portal: true,
		PortalMyNodesURL: "/u/my-nodes-page", PortalForwardsURL: "/u/forwards",
		PortalSharesURL: "/u/shares", PortalGameURL: "/u/game",
	})
	if err != nil {
		t.Fatal(err)
	}
	aside := asideBlock(t, string(full))
	for _, want := range []string{
		`href="/u/my-nodes-page"`, "我的节点",
		`href="/u/forwards"`, "我的转发",
		`href="/u/shares"`, "分享订阅",
		`href="/u/game"`, "游戏加速",
	} {
		if !strings.Contains(aside, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}

	bare, err := RenderPage(Info{Title: "T", Username: "alice", URL: "https://x/sub/abc", Portal: true})
	if err != nil {
		t.Fatal(err)
	}
	aside = asideBlock(t, string(bare))
	for _, unwanted := range []string{"我的节点", "我的转发", "分享订阅", "游戏加速"} {
		if strings.Contains(aside, unwanted) {
			t.Errorf("sidebar shows %q without its URL", unwanted)
		}
	}
}
