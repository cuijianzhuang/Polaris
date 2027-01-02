package panel

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/panel/vpnexport"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Client configuration export serving for the system-VPN inbounds:
// entitlement, credential assembly and HTTP handlers. The format
// matrix and the file builders live in internal/panel/vpnexport.

// vpnProfileParams assembles the per-user export parameters for a
// strongSwan inbound: the one assembly shared by the mobileconfig
// and every vpnexport builder (internal/panel/vpnexport).
func (s *Server) vpnProfileParams(in *store.Inbound, node *store.Node, u *store.User) vpnexport.Params {
	m := s.toModelInbound(in)
	params := vpnexport.Params{
		NodeName: node.Name, Tag: in.Tag, InboundID: in.ID,
		Proto: m.Protocol.Type, Host: nodeHost(node), Port: in.Port,
		Username: u.VPNUsername,
		PSK:      m.Protocol.VPNPSK, Group: m.Protocol.VPNGroup,
		DNS: m.Protocol.VPNDNS,
	}
	params.RemoteID = m.Security.ServerName
	if params.RemoteID == "" {
		params.RemoteID = params.Host
	}
	if u.VPNPasswordEnc != "" {
		params.Password = s.st.Box.MustOpen(u.VPNPasswordEnc)
	}
	if m.Protocol.Type == model.ProtoIKEv2 && m.Protocol.VPNSelfSigned && m.Security.CertificateID != "" {
		var cert store.Certificate
		if err := s.st.DB.First(&cert, "id = ?", m.Security.CertificateID).Error; err == nil {
			if block, _ := pem.Decode([]byte(cert.Cert)); block != nil {
				if parsed, err := x509.ParseCertificate(block.Bytes); err == nil {
					params.SelfCert, params.SelfDER = parsed, block.Bytes
				}
			}
		}
	}
	return params
}

// --- shared serving ---

type vpnExportFile struct {
	Filename    string
	ContentType string
	Body        string
}

var errVPNFormatUnsupported = errors.New("该入站不支持这种导出格式")

// vpnExportFor builds one export file for an entitled user. The
// caller has already verified entitlement.
func (s *Server) vpnExportFor(in *store.Inbound, node *store.Node, u *store.User, format string) (*vpnExportFile, error) {
	m := s.toModelInbound(in)
	formats := vpnexport.Formats(m.Protocol.Type)
	supported := false
	for _, f := range formats {
		if f == format {
			supported = true
		}
	}
	if !supported {
		return nil, errVPNFormatUnsupported
	}
	file := &vpnExportFile{
		Filename:    vpnexport.DownloadSafeName(in.Tag) + "." + vpnexport.FormatExt(format),
		ContentType: vpnexport.FormatContentType(format),
	}
	switch format {
	case vpnexport.FormatOVPN:
		cert, err := s.activeOVPNCert(u.ID)
		if err != nil {
			return nil, err
		}
		if cert == nil {
			if cert, err = s.issueOVPNCert(u); err != nil {
				return nil, err
			}
		}
		profile, err := s.assembleOVPN(u, in, node, cert)
		if err != nil {
			return nil, err
		}
		file.Body = profile
		return file, nil
	}
	params := s.vpnProfileParams(in, node, u)
	var err error
	switch format {
	case vpnexport.FormatMobileconfig:
		file.Body = vpnexport.BuildMobileconfig(params)
	case vpnexport.FormatSSWAN:
		file.Body, err = vpnexport.BuildSSWAN(params)
	case vpnexport.FormatPS1:
		file.Body, err = vpnexport.BuildWinPS1(params)
	case vpnexport.FormatTXT:
		file.Body = vpnexport.BuildParamsTXT(params)
	}
	if err != nil {
		return nil, err
	}
	return file, nil
}

func serveVPNExport(c *gin.Context, file *vpnExportFile) {
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", file.Filename))
	c.Data(http.StatusOK, file.ContentType, []byte(file.Body))
}

// entitledUser reports whether u may use the inbound.
func (s *Server) entitledUser(inboundID, userID string) (bool, error) {
	users, err := s.inboundUsers([]string{inboundID})
	if err != nil {
		return false, err
	}
	for _, x := range users[inboundID] {
		if x.ID == userID {
			return true, nil
		}
	}
	return false, nil
}

// portalVPNExport is GET /u/vpn/export/:inboundID?format=.
func (s *Server) portalVPNExport(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil {
		c.Redirect(http.StatusFound, portalPath)
		return
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ? AND core IN ?", c.Param("inboundID"),
		[]string{string(model.CoreStrongswan), string(model.CoreOpenVPN)}).Error; err != nil {
		c.String(http.StatusNotFound, "入站不存在")
		return
	}
	if in.Core == model.CoreStrongswan && !in.Enabled {
		c.String(http.StatusNotFound, "入站不存在")
		return
	}
	entitled, err := s.entitledUser(in.ID, u.ID)
	if err != nil {
		serverError(c, err)
		return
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
	file, err := s.vpnExportFor(&in, &node, u, c.Query("format"))
	if errors.Is(err, errVPNFormatUnsupported) {
		c.String(http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}
	serveVPNExport(c, file)
}

// adminVPNExportUsers is GET /inbounds/:id/vpn-export/users: the
// entitled users and the formats this inbound can export.
func (s *Server) adminVPNExportUsers(c *gin.Context) {
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", c.Param("id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "入站不存在"})
		return
	}
	m := s.toModelInbound(&in)
	formats := vpnexport.Formats(m.Protocol.Type)
	if formats == nil {
		badRequest(c, fmt.Errorf("该入站不是 VPN 入站"))
		return
	}
	users, err := s.inboundUsers([]string{in.ID})
	if err != nil {
		serverError(c, err)
		return
	}
	list := make([]gin.H, 0, len(users[in.ID]))
	for _, x := range users[in.ID] {
		list = append(list, gin.H{"id": x.ID, "username": x.Username, "vpnUsername": x.VPNUsername})
	}
	sort.Slice(list, func(i, j int) bool { return list[i]["username"].(string) < list[j]["username"].(string) })
	c.JSON(http.StatusOK, gin.H{"users": list, "formats": formats, "protocol": string(m.Protocol.Type)})
}

// adminVPNExport is GET /inbounds/:id/vpn-export?userId=&format=.
func (s *Server) adminVPNExport(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", c.Param("id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "入站不存在"})
		return
	}
	m := s.toModelInbound(&in)
	if vpnexport.Formats(m.Protocol.Type) == nil {
		badRequest(c, fmt.Errorf("该入站不是 VPN 入站"))
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Query("userId")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "用户不存在"})
		return
	}
	entitled, err := s.entitledUser(in.ID, u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	if !entitled {
		c.JSON(http.StatusForbidden, gin.H{"error": "该用户没有这个入站的使用权"})
		return
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
		serverError(c, err)
		return
	}
	file, err := s.vpnExportFor(&in, &node, &u, c.Query("format"))
	if errors.Is(err, errVPNFormatUnsupported) {
		badRequest(c, err)
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}
	serveVPNExport(c, file)
}
