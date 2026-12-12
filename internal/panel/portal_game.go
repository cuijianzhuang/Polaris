package panel

import (
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Game acceleration section of the user center (design
// docs/design/game-acceleration.md batch 3 / D7): the member sees
// their game entitlement and usage, the game nodes they can reach,
// and their independent game config (download / QR / import link),
// and can reset the game token — which also rotates the derived
// credential (batch 1), so configs already imported stop working
// while the ordinary subscription is untouched.
//
// Section visibility (decided here and asserted by tests): the
// section exists for a signed-in user only while the master switch
// game_accel_enabled is on (D9: off hides the section for everyone),
// and then only when the user holds a game entitlement or at least
// one game node is live. A user without an entitlement who can see
// the section gets a read-only explanation state instead of config
// controls; everyone else gets no nav entry and the page redirects
// to the portal home.
func (s *Server) portalGameVisible(u *store.User) bool {
	if u == nil || !s.gameAccelEnabled() {
		return false
	}
	if u.GameBillingMode != "" {
		return true
	}
	var n int64
	s.st.DB.Model(&store.NodeGame{}).Where("enabled = ? AND disabled = ?", true, false).Count(&n)
	return n > 0
}

type portalGameNodeRow struct {
	Name, Region, Line, Services, Latency string
}

type portalGameView struct {
	Title                                 string
	ReadOnly                              bool // no entitlement: explanation state, no config controls
	ModeText, SourceText, StatusText      string
	QuotaText, UsedText, RemainingText    string
	ExpireText, DevicesText, ServicesText string
	TimeMode                              bool
	TrafficMode                           bool
	ConfigURL                             string
	ImportURL                             template.URL
	QR                                    template.URL
	Reason                                string // the config endpoint's current placeholder reason, "" when live
	Nodes                                 []portalGameNodeRow
}

// portalGame is GET /u/game.
func (s *Server) portalGame(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil || !s.portalGameVisible(u) {
		c.Redirect(http.StatusFound, portalPath)
		return
	}
	data := portalGameView{
		Title: s.subTitle(s.st.GetSetting("site_title", "Polaris")),
		Nodes: s.portalGameNodeRows(u),
	}
	if u.GameBillingMode == "" {
		data.ReadOnly = true
		s.renderPortalSection(c, http.StatusOK, "game", "游戏加速", portalGameTpl, data, u)
		return
	}
	// First view of an entitled user whose token was never issued
	// (granted before tokens were born on grant, or by a path that
	// missed it): issue it now, or the config link below is a 404.
	if u.GameToken == "" {
		if err := s.ensureGameToken(u); err != nil {
			s.log.Warn("game token ensure failed", "user", u.ID, "err", err)
		}
	}
	switch u.GameBillingMode {
	case "traffic":
		data.ModeText = "流量套餐（按流量计费）"
		data.TrafficMode = true
		data.UsedText = bytesText(u.GameUsed)
		if u.GameUnlimited {
			data.QuotaText, data.RemainingText = "不限量", "不限量"
		} else {
			data.QuotaText = bytesText(u.GameTraffic)
			data.RemainingText = bytesText(max(0, u.GameTraffic-u.GameUsed))
		}
	case "time":
		data.ModeText = "计时套餐（按时长计费）"
		data.TimeMode = true
		data.UsedText = gameDurationText(u.GameTimeUsedSec)
		if u.GameUnlimited {
			data.QuotaText, data.RemainingText = "不限量", "不限量"
		} else {
			data.QuotaText = gameDurationText(u.GameTimeLimitSec)
			data.RemainingText = gameDurationText(max(0, u.GameTimeLimitSec-u.GameTimeUsedSec))
		}
	default:
		data.ModeText = "游戏权益异常"
	}
	switch u.GameSource {
	case "plan":
		data.SourceText = "套餐"
	case "grant":
		data.SourceText = "管理员直授"
	default:
		data.SourceText = "—"
	}
	if exp := gameEffectiveExpiry(u); exp != nil {
		data.ExpireText = exp.Format("2006-01-02 15:04")
	} else {
		data.ExpireText = "长期有效"
	}
	switch {
	case u.GameDevices > 0:
		data.DevicesText = fmt.Sprintf("%d 台", u.GameDevices)
	case u.DeviceLimit > 0:
		data.DevicesText = fmt.Sprintf("跟随账号（%d 台）", u.DeviceLimit)
	default:
		data.DevicesText = "不限"
	}
	if len(u.GameServices.V) == 0 {
		data.ServicesText = "全部区服"
	} else {
		data.ServicesText = gameServiceNamesText(u.GameServices.V, s.gameCatalog())
	}
	// The status line and the config notice share the config
	// endpoint's own verdict, so the page never promises more than
	// /sub/game/:token would deliver.
	_, _, reason := s.gameConfigFor(u)
	data.Reason = reason
	if reason == "" {
		data.StatusText = "正常"
	} else {
		data.StatusText = reason
	}
	data.ConfigURL = s.requestBase(c.Request) + "/sub/game/" + u.GameToken
	data.ImportURL = template.URL("sing-box://import-remote-profile?url=" +
		url.QueryEscape(data.ConfigURL+"?format=singbox") + "#" + url.PathEscape(data.Title))
	if png, err := qrcode.Encode(data.ConfigURL, qrcode.Medium, 400); err == nil {
		data.QR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
	}
	s.renderPortalSection(c, http.StatusOK, "game", "游戏加速", portalGameTpl, data, u)
}

// portalGameResetToken is POST /u/game/reset-token: the member-side
// game token reset. It only ever touches the signed-in user's own
// token (the handler takes no user id), and only when they hold an
// entitlement — the button exists only on the entitled view.
func (s *Server) portalGameResetToken(c *gin.Context) {
	if !portalWrite(c) {
		return
	}
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请重新登录"})
		return
	}
	if !s.ticketLimit.Allow(clientIP(c.Request)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "操作太频繁，请稍后再试"})
		return
	}
	if u.GameBillingMode == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "账号未开通游戏加速"})
		return
	}
	if err := s.resetGameToken(u); err != nil {
		serverError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.reset_game_token", u.Username, "user center", clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true, "url": s.requestBase(c.Request) + "/sub/game/" + u.GameToken})
}

// portalGameNodeRows renders the reachable game nodes for the
// section: name, region, line type, the services this user could
// play on the node, and the freshest probe latency when the node
// probe data has one (D7: no data, no figure — never invented).
func (s *Server) portalGameNodeRows(u *store.User) []portalGameNodeRow {
	reach, err := s.gameReachableNodes(u)
	if err != nil {
		s.log.Warn("portal game node listing failed", "user", u.ID, "err", err)
		return nil
	}
	ids := make([]string, 0, len(reach))
	for i := range reach {
		ids = append(ids, reach[i].node.ID)
	}
	sum := s.latencySummary(ids, time.Now().UTC())
	catalog := s.gameCatalog()
	rows := make([]portalGameNodeRow, 0, len(reach))
	for i := range reach {
		r := &reach[i]
		region := strings.TrimSpace(r.node.Flag + " " + r.node.Region)
		if region == "" {
			region = "—"
		}
		rows = append(rows, portalGameNodeRow{
			Name:     orDefault(r.node.Name, r.node.ID),
			Region:   region,
			Line:     gameLineTypeText(r.role.LineType),
			Services: gameServiceNamesText(coveredServiceKeys(u.GameServices.V, r.role.Services.V, catalog), catalog),
			Latency:  portalGameLatencyText(sum, r.node.ID),
		})
	}
	return rows
}

// portalGameLatencyText renders a node's freshest successful probe
// figure across its targets from the existing node-probe data
// (latencySummary). No successful probe — never probed, or every
// probe failed — renders empty and the page omits the figure.
func portalGameLatencyText(sum map[string]map[string]*latencyNow, nodeID string) string {
	var best *latencyNow
	for _, ln := range sum[nodeID] {
		if ln == nil || ln.Ms <= 0 {
			continue
		}
		if best == nil || ln.At.After(best.At) {
			best = ln
		}
	}
	if best == nil {
		return ""
	}
	return fmt.Sprintf("约 %d ms", int(best.Ms+0.5))
}

// gameLineTypeText labels a NodeGame line type for display (D1: the
// line type is presentation only, it never changes forwarding).
func gameLineTypeText(t string) string {
	switch t {
	case "iplc":
		return "IPLC 专线"
	case "iepl":
		return "IEPL 专线"
	case "ix":
		return "IX 中转"
	case "bgp":
		return "普通 BGP"
	case "":
		return "—"
	}
	return t
}

// gameServiceNamesText joins catalogue display names for service
// keys, falling back to the raw key for entries the catalogue no
// longer carries.
func gameServiceNamesText(keys []string, catalog []model.GameService) string {
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		name := k
		for _, svc := range catalog {
			if svc.Key == k {
				name = svc.Name
				break
			}
		}
		names = append(names, name)
	}
	return strings.Join(names, "、")
}

// gameDurationText renders a seconds count the way the portal shows
// time quotas: hours and minutes, seconds only below a minute.
func gameDurationText(sec int64) string {
	if sec <= 0 {
		return "0 分钟"
	}
	h, m, rest := sec/3600, (sec%3600)/60, sec%60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%d 小时 %d 分钟", h, m)
	case h > 0:
		return fmt.Sprintf("%d 小时", h)
	case m > 0:
		return fmt.Sprintf("%d 分钟", m)
	default:
		return fmt.Sprintf("%d 秒", rest)
	}
}

// gameEffectiveExpiry is when u's game service stops on the expiry
// axis: the earlier of the entitlement's own expiry and the
// account's (D3/D4), nil when neither is set.
func gameEffectiveExpiry(u *store.User) *time.Time {
	exp := u.GameExpireAt
	if u.ExpireAt != nil && (exp == nil || u.ExpireAt.Before(*exp)) {
		exp = u.ExpireAt
	}
	return exp
}

//go:embed assets/portal-game.html
var portalGameHTML string

var portalGameTpl = template.Must(template.New("game").Parse(portalGameHTML))
