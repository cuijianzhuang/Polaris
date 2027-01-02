package vpnexport

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Client configuration export for the system-VPN inbounds, in every
// format a device platform can consume (the Apple .mobileconfig
// stays the password-free one-tap path):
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
	FormatMobileconfig = "mobileconfig"
	FormatSSWAN        = "sswan"
	FormatPS1          = "ps1"
	FormatTXT          = "txt"
	FormatOVPN         = "ovpn"
)

// Formats lists the downloadable formats for a protocol,
// in display order.
func Formats(proto model.Protocol) []string {
	switch proto {
	case model.ProtoIKEv2:
		return []string{FormatMobileconfig, FormatSSWAN, FormatPS1, FormatTXT}
	case model.ProtoL2TP:
		return []string{FormatMobileconfig, FormatPS1, FormatTXT}
	case model.ProtoIPSec:
		return []string{FormatMobileconfig, FormatTXT}
	case model.ProtoOpenVPN:
		return []string{FormatOVPN}
	}
	return nil
}

// FormatExt is the file extension for a format.
func FormatExt(format string) string {
	switch format {
	case FormatMobileconfig:
		return "mobileconfig"
	case FormatSSWAN:
		return "sswan"
	case FormatPS1:
		return "ps1"
	case FormatTXT:
		return "txt"
	case FormatOVPN:
		return "ovpn"
	}
	return "txt"
}

// FormatContentType is the download Content-Type for a format.
func FormatContentType(format string) string {
	switch format {
	case FormatMobileconfig:
		return "application/x-apple-aspen-config"
	case FormatSSWAN:
		return "application/json"
	case FormatOVPN:
		return "application/x-openvpn-profile"
	}
	return "text/plain; charset=utf-8"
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

// BuildSSWAN renders the Android strongSwan profile (IKEv2 only).
func BuildSSWAN(p Params) (string, error) {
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

// BuildWinPS1 renders the Windows connection script.
func BuildWinPS1(p Params) (string, error) {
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

func protoLabel(proto model.Protocol) string {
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

// BuildParamsTXT renders the plain-text parameter card.
func BuildParamsTXT(p Params) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Polaris VPN 参数卡 · %s\n", p.NodeName)
	b.WriteString("================================\n")
	fmt.Fprintf(&b, "协议：%s\n", protoLabel(p.Proto))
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

// DownloadSafeName maps a tag to a download-safe file stem.
func DownloadSafeName(tag string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, tag)
}
