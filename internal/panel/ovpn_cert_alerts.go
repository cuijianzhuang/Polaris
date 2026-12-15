package panel

import (
	"fmt"
	"math"
	"time"

	"gorm.io/gorm/clause"

	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN certificate expiry alerts (audit ovpn-panel §9): the module
// page banner only reaches an admin who happens to open /openvpn, so
// this hourly scan (leader only, registered in startJobs) pushes the
// same warnings out through the panel's existing notification bus —
// s.notify fans out to the Telegram admins, the admin mailbox and
// subscribed webhooks, with per-channel toggles under the notification
// policy (kind ovpn_cert_expiry). Nothing here is a new channel.
//
// Coverage: user client certificates, the signing CA, a rotation
// predecessor CA (its NotAfter is the hard deadline by which it must
// be retired and its remaining clients reissued) and per-inbound
// server certificates. Two tiers, 30 and 7 days; OVPNCertAlert rows
// make each (subject, tier, expiry) fire exactly once — a reissue
// moves ExpiresAt and warns on the new certificate's own schedule.
// Already-expired or revoked certificates never alert: expiry is a
// fact the roster shows, not a warning that can still be acted on.
// The switch ovpn_cert_alert_enabled defaults on, matching the
// resource alerts (resource_alert_enabled).

const ovpnCertAlertKind = "ovpn_cert_expiry"

// ovpnCertAlertTier returns the warning tier (days) for an expiry at
// now: 7 inside the last week, 30 inside the last month, 0 when the
// certificate is already expired or still further out.
func ovpnCertAlertTier(expiresAt, now time.Time) int {
	if !expiresAt.After(now) {
		return 0
	}
	switch left := expiresAt.Sub(now); {
	case left <= 7*24*time.Hour:
		return 7
	case left <= 30*24*time.Hour:
		return 30
	}
	return 0
}

func ovpnCertDaysLeft(expiresAt, now time.Time) int {
	return int(math.Ceil(expiresAt.Sub(now).Hours() / 24))
}

// claimOVPNCertAlert records the (subject, tier, expiry) warning as
// sent and reports whether this caller won it. The insert-or-match is
// one statement, so two evaluators can never both send.
func (s *Server) claimOVPNCertAlert(subject string, tier int, expiresAt, now time.Time) bool {
	row := store.OVPNCertAlert{Subject: subject, Tier: tier, ExpiresAt: expiresAt, SentAt: now}
	res := s.st.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		s.log.Error("ovpn cert alerts: claim", "subject", subject, "tier", tier, "err", res.Error)
		return false
	}
	if res.RowsAffected == 1 {
		return true
	}
	// A row exists: it only suppresses this warning when it was sent
	// for this same expiry (a reissue must warn again).
	var old store.OVPNCertAlert
	if err := s.st.DB.First(&old, "subject = ? AND tier = ?", subject, tier).Error; err != nil {
		return false
	}
	if old.ExpiresAt.Equal(expiresAt) {
		return false
	}
	upd := s.st.DB.Model(&store.OVPNCertAlert{}).
		Where("subject = ? AND tier = ? AND expires_at = ?", subject, tier, old.ExpiresAt).
		Updates(map[string]any{"expires_at": expiresAt, "sent_at": now})
	if upd.Error != nil {
		s.log.Error("ovpn cert alerts: reclaim", "subject", subject, "tier", tier, "err", upd.Error)
		return false
	}
	return upd.RowsAffected == 1
}

// alertOVPNCert sends one tier warning for one certificate subject,
// claiming the dedup row first (the license-expiry pattern: record,
// then notify, so a crash between the two loses at most one warning
// instead of repeating it every hour).
func (s *Server) alertOVPNCert(subject, label string, expiresAt, now time.Time, hint string) {
	tier := ovpnCertAlertTier(expiresAt, now)
	if tier == 0 || !s.claimOVPNCertAlert(subject, tier, expiresAt, now) {
		return
	}
	s.notify(Event{Kind: ovpnCertAlertKind, ResourceID: subject,
		Text: fmt.Sprintf("⏰ OpenVPN 证书即将到期\n%s 将于 %s 到期（剩余 %d 天）。\n%s",
			label, expiresAt.Local().Format("2006-01-02"), ovpnCertDaysLeft(expiresAt, now), hint),
		Data: map[string]any{"subject": subject, "tier_days": tier, "expires_at": expiresAt.UTC().Format(time.RFC3339)}})
}

func (s *Server) checkOVPNCertAlerts() { s.checkOVPNCertAlertsAt(time.Now().UTC()) }

func (s *Server) checkOVPNCertAlertsAt(now time.Time) {
	if s.st.GetSetting("ovpn_cert_alert_enabled", "true") == "false" {
		return
	}
	window := now.Add(30 * 24 * time.Hour)

	// User client certificates.
	var certs []store.UserOVPNCert
	if err := s.st.DB.Where("revoked_at IS NULL AND expires_at > ? AND expires_at <= ?", now, window).
		Order("expires_at").Find(&certs).Error; err != nil {
		s.log.Error("ovpn cert alerts: list user certs", "err", err)
	} else {
		users := map[string]store.User{}
		for _, cert := range certs {
			u, ok := users[cert.UserID]
			if !ok {
				s.st.DB.Select("id", "username", "vpn_username").First(&u, "id = ?", cert.UserID)
				users[cert.UserID] = u
			}
			label := fmt.Sprintf("用户 %s（VPN 用户名 %s）的客户端证书", u.Username, u.VPNUsername)
			if u.VPNUsername == "" {
				label = fmt.Sprintf("用户 %s 的客户端证书", u.Username)
			}
			s.alertOVPNCert("user:"+cert.ID, label, cert.ExpiresAt, now,
				"处理：到「用户管理」打开该用户抽屉重签 OpenVPN 证书，或在 OpenVPN 模块页的证书名册中重签；重签后提醒用户重新下载 .ovpn。")
		}
	}

	// The signing CA and a rotation predecessor. CA expiry is parsed
	// from the stored PEM; a row that does not parse is skipped rather
	// than guessed at.
	var cas []store.VPNCa
	if err := s.st.DB.Where("id IN ?", []string{ovpnCAID, ovpnCAPreviousID}).Find(&cas).Error; err != nil {
		s.log.Error("ovpn cert alerts: list CAs", "err", err)
	} else {
		for _, row := range cas {
			exp, err := pki.ParseCertExpiry([]byte(row.CertPEM))
			if err != nil || ovpnCertAlertTier(exp, now) == 0 {
				continue
			}
			if row.ID == ovpnCAPreviousID {
				s.alertOVPNCert("ca:previous", "OpenVPN 旧 CA（轮换并行信任中）", exp, now,
					"处理：旧 CA 到期即退出信任的最后期限——到期前到「设置 → VPN」或 OpenVPN 模块页退役旧 CA，并确认仍在用旧证书的客户端已重签并重新下载 .ovpn。")
			} else {
				s.alertOVPNCert("ca:default", "OpenVPN CA", exp, now,
					"处理：CA 到期后全网 OpenVPN 证书将无法验证——到期前到「设置 → VPN」或 OpenVPN 模块页轮换 CA，并让所有客户端重签证书、重新下载 .ovpn。")
			}
		}
	}

	// Per-inbound server certificates (auto-resigned 30 days out by
	// the spec builder; an alert here means that safety net did not
	// fire, e.g. the inbound is disabled or the node is gone).
	var serverCerts []store.OVPNServerCert
	if err := s.st.DB.Where("expires_at > ? AND expires_at <= ?", now, window).
		Order("expires_at").Find(&serverCerts).Error; err != nil {
		s.log.Error("ovpn cert alerts: list server certs", "err", err)
	} else {
		for _, sc := range serverCerts {
			label := fmt.Sprintf("入站 %s 的 OpenVPN 服务端证书", sc.InboundID)
			var in store.Inbound
			if err := s.st.DB.Select("id", "tag").First(&in, "id = ?", sc.InboundID).Error; err == nil && in.Tag != "" {
				label = fmt.Sprintf("入站「%s」的 OpenVPN 服务端证书", in.Tag)
			}
			s.alertOVPNCert("server:"+sc.InboundID, label, sc.ExpiresAt, now,
				"处理：服务端证书通常在到期前 30 天由面板自动重签；若收到此告警，请检查该入站在入站页是否启用、节点是否在线，确认后等待下一次规格下发或手动触发下发。")
		}
	}
}
