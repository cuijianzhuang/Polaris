package panel

import (
	_ "embed"
	"html/template"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Portal "client download" section (client distribution, design
// polaris-client-plan C3 server side): shows the release the panel
// currently mirrors — version, release notes summary, per-platform
// download buttons served by the panel itself — or a plain
// "not available yet" state when nothing has been synced. Visible
// to any signed-in portal user while client_dist_enabled is on.

func (s *Server) portalClientVisible(u *store.User) bool {
	return u != nil && s.clientDistEnabled()
}

type portalClientAssetRow struct {
	Name, Arch, SizeText, SHA256, URL string
}

type portalClientGroup struct {
	Label  string
	Assets []portalClientAssetRow
}

type portalClientView struct {
	Title         string
	Lang          string
	HasRelease    bool
	Version       string
	PublishedText string
	SyncedText    string
	Notes         []string // release notes, split into paragraphs (summary length)
	Groups        []portalClientGroup
}

var clientDistOSOrder = []struct{ os, label string }{
	{"windows", "Windows"},
	{"darwin", "macOS"},
	{"linux", "Linux"},
}

// clientNotesSummary flattens the release body into plain-text
// paragraphs for the portal page, capped so a long changelog does
// not flood the section.
func clientNotesSummary(body string) []string {
	var out []string
	total := 0
	for _, p := range strings.Split(body, "\n") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		r := []rune(p)
		if total+len(r) > 1200 {
			if remain := 1200 - total; remain > 40 {
				out = append(out, string(r[:remain])+"…")
			}
			break
		}
		total += len(r)
		out = append(out, p)
		if len(out) >= 10 {
			break
		}
	}
	return out
}

// portalClientDownload is GET /u/client.
func (s *Server) portalClientDownload(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil || !s.portalClientVisible(u) {
		c.Redirect(http.StatusFound, portalPath)
		return
	}
	data := portalClientView{
		Title: s.subTitle(s.st.GetSetting("site_title", "Polaris")),
		Lang:  portalLang(c),
	}
	if rel, ok := s.currentClientRelease(); ok {
		data.HasRelease = true
		data.Version = rel.Version
		data.PublishedText = rel.PublishedAt.Format("2006-01-02")
		data.SyncedText = rel.SyncedAt.Format("2006-01-02 15:04")
		data.Notes = clientNotesSummary(rel.Notes)
		byOS := map[string][]portalClientAssetRow{}
		for _, a := range rel.Assets.V {
			byOS[a.OS] = append(byOS[a.OS], portalClientAssetRow{
				Name: a.Name, Arch: a.Arch, SizeText: bytesText(a.Size),
				SHA256: a.SHA256, URL: "/client-download/" + a.Name,
			})
		}
		for _, g := range clientDistOSOrder {
			if rows := byOS[g.os]; len(rows) > 0 {
				data.Groups = append(data.Groups, portalClientGroup{Label: g.label, Assets: rows})
			}
		}
	}
	s.renderPortalSection(c, http.StatusOK, "client", "客户端下载", portalClientTpl, data, u)
}

//go:embed assets/portal-client.html
var portalClientHTML string

var portalClientTpl = template.Must(template.New("client").Parse(portalClientHTML))
