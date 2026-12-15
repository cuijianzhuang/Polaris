package panel

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Client configuration export for the system-VPN inbounds, in every
// format a device platform can consume (the Apple .mobileconfig in
// mobileconfig.go stays the password-free one-tap path):
//
//	ikev2:  mobileconfig, sswan (Android strongSwan), ps1, txt
//	l2tp:   mobileconfig, ps1, txt
//	ipsec:  mobileconfig, txt   (no .sswan: the strongSwan Android
//	        app only speaks IKEv2 and refuses IKEv1/PSK by design;
//	        Android uses its built-in "IPSec Xauth PSK" client with
//	        the .txt card. No .ps1 either: Windows has no native
//	        XAUTH client.)
//	openvpn: ovpn (already platform-universal)
//
// The .sswan and .txt files carry the user's own VPN password: they
// are credential files the entitled user (or an admin, for that
// user) downloads over an authenticated session — the same trust
// level as the portal showing the PSK. The .ps1 only creates the
// connection; Windows prompts for the password on first connect.

const (
	vpnFormatMobileconfig = "mobileconfig"
	vpnFormatSSWAN        = "sswan"
	vpnFormatPS1          = "ps1"
	vpnFormatTXT          = "txt"
	vpnFormatOVPN         = "ovpn"
)

// vpnExportFormats lists the downloadable formats for a protocol,
// in display order.
func vpnExportFormats(proto model.Protocol) []string {
	switch proto {
	case model.ProtoIKEv2:
		return []string{vpnFormatMobileconfig, vpnFormatSSWAN, vpnFormatPS1, vpnFormatTXT}
	case model.ProtoL2TP:
		return []string{vpnFormatMobileconfig, vpnFormatPS1, vpnFormatTXT}
	case model.ProtoIPSec:
		return []string{vpnFormatMobileconfig, vpnFormatTXT}
	case model.ProtoOpenVPN:
		return []string{vpnFormatOVPN}
	}
	return nil
}

func vpnFormatExt(format string) string {
	switch format {
	case vpnFormatMobileconfig:
		return "mobileconfig"
	case vpnFormatSSWAN:
		return "sswan"
	case vpnFormatPS1:
		return "ps1"
	case vpnFormatTXT:
		return "txt"
	case vpnFormatOVPN:
		return "ovpn"
	}
	return "txt"
}

func vpnFormatContentType(format string) string {
	switch format {
	case vpnFormatMobileconfig:
		return "application/x-apple-aspen-config"
	case vpnFormatSSWAN:
		return "application/json"
	case vpnFormatOVPN:
		return "application/x-openvpn-profile"
	}
	return "text/plain; charset=utf-8"
}

// vpnProfileParams assembles the per-user export parameters for a
// strongSwan inbound: the one assembly shared by the mobileconfig
// and every vpnexport builder.
func (s *Server) vpnProfileParams(in *store.Inbound, node *store.Node, u *store.User) mobileconfigParams {
	m := s.toModelInbound(in)
	params := mobileconfigParams{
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

// --- .sswan (Android strongSwan, IKEv2 only) ---

// Field layout follows the strongSwan Android profile format
// (docs.strongswan.org, "VPN Profile Import"): uuid / name / type
// are required, remote.cert pins a self-signed server certificate
// exactly like the mobileconfig root payload does.
type sswanProfile struct {
	UUID        string      `json:"uuid"`
	Name        string      `json:"name"`
	Type        string      `json:"type"`
	Remote      sswanRemote `json:"remote"`
	Local       sswanLocal  `json:"local"`
	IKEProposal string      `json:"ike-proposal,omitempty"`
	ESPProposal string      `json:"esp-proposal,omitempty"`
	DNSServers  []string    `json:"dns-servers,omitempty"`
}

type sswanRemote struct {
	Addr string `json:"addr"`
	ID   string `json:"id,omitempty"`
	Port int    `json:"port,omitempty"`
	Cert string `json:"cert,omitempty"`
}

type sswanLocal struct {
	EAPID        string `json:"eap_id,omitempty"`
	SharedSecret string `json:"shared_secret,omitempty"`
}

func buildSSWAN(p mobileconfigParams) (string, error) {
	if p.Proto != model.ProtoIKEv2 {
		return "", fmt.Errorf("sswan 只支持 IKEv2 入站")
	}
	prof := sswanProfile{
		UUID: newProfileUUID(),
		Name: p.NodeName,
		Type: "ikev2-eap",
		Remote: sswanRemote{
			Addr: p.Host,
			ID:   p.RemoteID,
		},
		Local: sswanLocal{
			EAPID:        p.Username,
			SharedSecret: p.Password,
		},
		// The server's first-choice proposals (and the same
		// transforms the mobileconfig pins).
		IKEProposal: "aes256-sha256-modp2048",
		ESPProposal: "aes256gcm16-sha256-modp2048",
		DNSServers:  p.DNS,
	}
	if p.Port != 0 && p.Port != 500 {
		prof.Remote.Port = p.Port
	}
	if p.SelfDER != nil {
		prof.Remote.Cert = base64.StdEncoding.EncodeToString(p.SelfDER)
	}
	b, err := json.MarshalIndent(prof, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

// --- .ps1 (Windows) ---

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func buildWinPS1(p mobileconfigParams) (string, error) {
	name := "Polaris " + p.Tag
	var b strings.Builder
	fmt.Fprintf(&b, "# Polaris VPN · %s\n", p.NodeName)
	switch p.Proto {
	case model.ProtoIKEv2:
		b.WriteString("# IKEv2：在管理员 PowerShell 中运行一次即可创建连接；首次连接时输入 VPN 用户名与密码。\n")
		if p.SelfDER != nil {
			b.WriteString("# 注意：该入站使用面板自签证书，连接前需先把服务器证书导入「受信任的根证书颁发机构」。\n")
		}
		if p.RemoteID != "" && p.RemoteID != p.Host {
			fmt.Fprintf(&b, "# 服务器证书名称（远程 ID）：%s\n", p.RemoteID)
		}
		b.WriteString("$EapXml = @'\n")
		b.WriteString(`<EapHostConfig xmlns="http://www.microsoft.com/provisioning/EapHostConfig"><EapMethod><Type xmlns="http://www.microsoft.com/provisioning/EapCommon">26</Type><VendorId xmlns="http://www.microsoft.com/provisioning/EapCommon">0</VendorId><VendorType xmlns="http://www.microsoft.com/provisioning/EapCommon">0</VendorType><AuthorId xmlns="http://www.microsoft.com/provisioning/EapCommon">0</AuthorId></EapMethod><Config xmlns="http://www.microsoft.com/provisioning/EapHostConfig"><Eap xmlns="http://www.microsoft.com/provisioning/BaseEapConnectionPropertiesV1"><Type>26</Type><EapType xmlns="http://www.microsoft.com/provisioning/MsChapV2ConnectionPropertiesV1"><UseWinLogonCredentials>false</UseWinLogonCredentials></EapType></Eap></Config></EapHostConfig>`)
		b.WriteString("\n'@\n")
		fmt.Fprintf(&b, "Add-VpnConnection -Name %s -ServerAddress %s -TunnelType Ikev2 -AuthenticationMethod Eap -EapConfigXmlStream ([xml]$EapXml) -EncryptionLevel Required -SplitTunneling:$false -Force\n", psQuote(name), psQuote(p.Host))
		// SA parameters identical to the mobileconfig / server
		// first-choice proposals: IKE AES-256 + SHA-256 + DH14,
		// ESP AES-256-GCM + PFS DH14.
		fmt.Fprintf(&b, "Set-VpnConnectionIPsecConfiguration -ConnectionName %s -AuthenticationTransformConstants GCMAES256 -CipherTransformConstants GCMAES256 -EncryptionMethod AES256 -IntegrityCheckMethod SHA256 -DHGroup Group14 -PfsGroup PFS2048 -Force\n", psQuote(name))
	case model.ProtoL2TP:
		b.WriteString("# L2TP/IPsec：在管理员 PowerShell 中运行一次即可创建连接；首次连接时输入 VPN 用户名与密码。\n")
		fmt.Fprintf(&b, "Add-VpnConnection -Name %s -ServerAddress %s -TunnelType L2tp -L2tpPsk %s -AuthenticationMethod MSChapv2,Chap -EncryptionLevel Optional -SplitTunneling:$false -Force\n", psQuote(name), psQuote(p.Host), psQuote(p.PSK))
	default:
		return "", fmt.Errorf("协议 %s 没有 Windows 脚本导出", p.Proto)
	}
	return b.String(), nil
}

// --- .txt parameter card ---

func vpnProtoLabel(proto model.Protocol) string {
	switch proto {
	case model.ProtoIKEv2:
		return "IKEv2"
	case model.ProtoL2TP:
		return "L2TP/IPsec"
	case model.ProtoIPSec:
		return "IPsec (XAUTH)"
	case model.ProtoOpenVPN:
		return "OpenVPN"
	}
	return string(proto)
}

func buildParamsTXT(p mobileconfigParams) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Polaris VPN 参数卡 · %s\n", p.NodeName)
	b.WriteString("================================\n")
	fmt.Fprintf(&b, "协议：%s\n", vpnProtoLabel(p.Proto))
	fmt.Fprintf(&b, "服务器：%s\n", p.Host)
	switch p.Proto {
	case model.ProtoIKEv2:
		fmt.Fprintf(&b, "远程 ID：%s\n", p.RemoteID)
		fmt.Fprintf(&b, "用户名：%s\n", p.Username)
		fmt.Fprintf(&b, "密码：%s\n", p.Password)
		b.WriteString("说明：iOS / macOS 优先用描述文件一键安装；Android 可用 strongSwan 导入 .sswan；Windows 可用 .ps1 脚本创建连接。手动填写时类型选 IKEv2、认证方式选用户名+密码（EAP）。\n")
		if p.SelfDER != nil {
			b.WriteString("注意：该入站使用面板自签证书，手动配置前需先导入服务器证书并钉扎信任，否则连不上。\n")
		}
	case model.ProtoL2TP:
		if p.Port != 0 {
			fmt.Fprintf(&b, "端口：%d\n", p.Port)
		}
		fmt.Fprintf(&b, "预共享密钥 (PSK)：%s\n", p.PSK)
		fmt.Fprintf(&b, "用户名：%s\n", p.Username)
		fmt.Fprintf(&b, "密码：%s\n", p.Password)
		b.WriteString("说明：系统设置里新建 L2TP/IPsec 连接（Android 选「L2TP/IPSec PSK」），IPSec 预共享密钥填上面的 PSK，账号填用户名与密码。\n")
	case model.ProtoIPSec:
		if p.Group != "" {
			fmt.Fprintf(&b, "组名：%s\n", p.Group)
		}
		fmt.Fprintf(&b, "组 PSK（共享密钥）：%s\n", p.PSK)
		fmt.Fprintf(&b, "用户名：%s\n", p.Username)
		fmt.Fprintf(&b, "密码：%s\n", p.Password)
		b.WriteString("说明：iOS / macOS 优先用描述文件；Android 用系统自带「IPSec Xauth PSK」客户端：IPSec 预共享密钥填组 PSK、IPSec 标识符填组名，再填 XAUTH 用户名与密码。Windows 无原生 XAUTH 客户端。\n")
	}
	if len(p.DNS) > 0 {
		fmt.Fprintf(&b, "DNS：%s\n", strings.Join(p.DNS, ", "))
	}
	return b.String()
}

// --- shared serving ---

type vpnExportFile struct {
	Filename    string
	ContentType string
	Body        string
}

var errVPNFormatUnsupported = errors.New("该入站不支持这种导出格式")

func downloadSafeName(tag string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, tag)
}

// vpnExportFor builds one export file for an entitled user. The
// caller has already verified entitlement.
func (s *Server) vpnExportFor(in *store.Inbound, node *store.Node, u *store.User, format string) (*vpnExportFile, error) {
	m := s.toModelInbound(in)
	formats := vpnExportFormats(m.Protocol.Type)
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
		Filename:    downloadSafeName(in.Tag) + "." + vpnFormatExt(format),
		ContentType: vpnFormatContentType(format),
	}
	switch format {
	case vpnFormatOVPN:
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
	case vpnFormatMobileconfig:
		file.Body = buildMobileconfig(params)
	case vpnFormatSSWAN:
		file.Body, err = buildSSWAN(params)
	case vpnFormatPS1:
		file.Body, err = buildWinPS1(params)
	case vpnFormatTXT:
		file.Body = buildParamsTXT(params)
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
	formats := vpnExportFormats(m.Protocol.Type)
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
	if vpnExportFormats(m.Protocol.Type) == nil {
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
