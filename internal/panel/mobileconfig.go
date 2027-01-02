package panel

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/panel/vpnexport"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// portalVPNMobileconfig is GET /u/vpn/mobileconfig/:inboundID.
func (s *Server) portalVPNMobileconfig(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil {
		c.Redirect(http.StatusFound, portalPath)
		return
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ? AND core = ? AND enabled = ?", c.Param("inboundID"), model.CoreStrongswan, true).Error; err != nil {
		c.String(http.StatusNotFound, "入站不存在")
		return
	}
	users, err := s.inboundUsers([]string{in.ID})
	if err != nil {
		serverError(c, err)
		return
	}
	entitled := false
	for _, x := range users[in.ID] {
		if x.ID == u.ID {
			entitled = true
		}
	}
	if !entitled {
		c.String(http.StatusForbidden, "你的账号没有这个入站的使用权")
		return
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
		serverError(c, err)
		return
	}
	profile := vpnexport.BuildMobileconfig(s.vpnProfileParams(&in, &node, u))
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.mobileconfig\"", in.Tag))
	c.Data(http.StatusOK, "application/x-apple-aspen-config", []byte(profile))
}
