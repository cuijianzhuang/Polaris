package panel

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Traditional VPN support (IKEv2 / L2TP, design vpn-protocols): the
// panel-side credential handling. VPN credentials are independent of
// the login password (D3) because EAP-MSCHAPv2 / CHAP servers need a
// recoverable secret; the password is Box-sealed at rest and never
// appears in API responses or audit details.

var vpnUsernameRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,64}$`)

// validateVPNUsername checks the shape of a VPN username: it becomes
// an EAP identity and a chap-secrets key, so it stays in the safe
// ASCII set and can never contain the '#' identity separator. It
// also rejects '~' explicitly: OpenVPN device certificates encode
// the device as CN = username + "~" + DeviceID (design
// openvpn-devices §2.2), so a username carrying '~' would make CNs
// ambiguous — the charset below already excludes it, this check
// names the reason.
func validateVPNUsername(name string) error {
	if strings.Contains(name, "~") {
		return fmt.Errorf("VPN 用户名不得包含 ~（OpenVPN 设备证书的 CN 分隔符）")
	}
	if !vpnUsernameRe.MatchString(name) {
		return fmt.Errorf("VPN 用户名只能用 1–64 位字母、数字、_ . -")
	}
	return nil
}

// applyVPNReq applies the VPN fields of a user request to u and
// returns an audit-safe change summary ("" when nothing changed). The
// caller persists u.
func (s *Server) applyVPNReq(u *store.User, req *userReq) (string, error) {
	// The OpenVPN per-user auth mode override rides along with the
	// VPN credential group (it is meaningless without the OpenVPN
	// credential context, and the user drawer edits them together).
	// It is NOT cleared by VPNClear: clearing credentials leaves the
	// user's stated auth preference intact.
	if req.OVPNModeOverride != nil {
		v := strings.TrimSpace(*req.OVPNModeOverride)
		switch v {
		case "", model.OVPNModeCertOnly, model.OVPNModeCertPass:
		default:
			return "", fmt.Errorf("OpenVPN 认证模式覆盖只能是 certonly / certpass 或留空（跟随入站）")
		}
		if v != u.OVPNModeOverride {
			u.OVPNModeOverride = v
			note := "设置了 OpenVPN 认证模式覆盖：" + v
			if v == "" {
				note = "清除了 OpenVPN 认证模式覆盖（跟随入站）"
			}
			rest, err := s.applyVPNReqRest(u, req)
			if err != nil {
				return "", err
			}
			if rest != "" {
				return note + "、" + rest, nil
			}
			return note, nil
		}
	}
	return s.applyVPNReqRest(u, req)
}

// applyVPNReqRest applies the credential fields (username /
// password / clear) of a user request.
func (s *Server) applyVPNReqRest(u *store.User, req *userReq) (string, error) {
	if req.VPNClear {
		if u.VPNUsername == "" && u.VPNPasswordEnc == "" {
			return "", nil
		}
		u.VPNUsername, u.VPNPasswordEnc = "", ""
		return "清除了 VPN 凭据", nil
	}
	var notes []string
	if req.VPNUsername != nil {
		name := strings.TrimSpace(*req.VPNUsername)
		if name != u.VPNUsername {
			if name != "" {
				if err := validateVPNUsername(name); err != nil {
					return "", err
				}
				var n int64
				if err := s.st.DB.Model(&store.User{}).Where("vpn_username = ? AND id <> ?", name, u.ID).Count(&n).Error; err != nil {
					return "", err
				}
				if n > 0 {
					return "", fmt.Errorf("VPN 用户名 %q 已被其他用户占用", name)
				}
			}
			u.VPNUsername = name
			notes = append(notes, "设置了 VPN 用户名")
		}
	}
	if req.VPNPassword != "" {
		if len(req.VPNPassword) < 6 || len(req.VPNPassword) > 64 {
			return "", fmt.Errorf("VPN 密码长度需在 6–64 位之间")
		}
		u.VPNPasswordEnc = s.st.Box.Seal(req.VPNPassword)
		notes = append(notes, "设置了 VPN 密码")
	}
	return strings.Join(notes, "、"), nil
}
