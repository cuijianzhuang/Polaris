package panel

import (
	"html/template"

	"github.com/cuijianzhuang/polaris/internal/license"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
	"github.com/gin-gonic/gin"
)

func (s *Server) renderPortalSection(c *gin.Context, status int, active, title string, tpl *template.Template, data any, user *store.User) {
	nav := sub.PortalNavigation{Title: s.subTitle(s.st.GetSetting("site_title", "Polaris")), Active: active, PageTitle: title, Lang: portalLang(c), Guest: user == nil, Registration: s.mailRegisterOn()}
	if user != nil {
		nav.Username, nav.Email = user.Username, user.Email
	}
	if s.webShopOn() {
		nav.ShopURL = shopWebPath
	}
	if s.ticketsOn() {
		nav.TicketsURL = portalPath + "/tickets"
	}
	if user != nil && s.aiPortalOn() {
		nav.AIURL = portalPath + "/assistant"
	}
	if user != nil && s.effectiveUserNodesMode() != userNodesOff {
		nav.MyNodesURL = portalPath + "/my-nodes-page"
	}
	if user != nil && user.FwdMax > 0 && s.license().Allow(license.FeaturePlanAddons) {
		nav.ForwardsURL = portalPath + "/forwards"
	}
	if s.shareCreationOpen() {
		nav.SharesURL = portalPath + "/shares"
	}
	if user != nil && s.portalGameVisible(user) {
		nav.GameURL = portalPath + "/game"
	}
	if user != nil && s.portalVPNVisible(user) {
		nav.VPNURL = portalPath + "/vpn"
	}
	if user != nil && s.portalClientVisible(user) {
		nav.ClientURL = portalPath + "/client"
	}
	page, err := sub.RenderPortalSection(nav, tpl, data)
	if err != nil {
		serverError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Data(status, "text/html; charset=utf-8", page)
}
