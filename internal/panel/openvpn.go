package panel

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN module, panel side (design openvpn-module): the panel-wide
// VPN CA, per-user client certificates, per-inbound server
// certificates and the CRL. All private keys stay in the panel
// (design D5): nodes receive only their server certificate, the CA
// certificate and the CRL through the spec.
//
// The cert validity is an internal product default (design §11 Q7),
// not an admin-facing setting.

const ovpnCertValidityDays = 825
const ovpnCAID = "default"
const ovpnCAPreviousID = "previous"

// ovpnMaxDevicesSetting caps how many OpenVPN devices (the default
// device plus named devices, design openvpn-devices) one user may
// hold certificates for. Seeded by defaultSettings; 0 or a negative
// value means unlimited. Batch 0 registered the setting; batch 1
// enforces it on every issuance that creates a new device.
const ovpnMaxDevicesSetting = "ovpn_max_devices_per_user"
const ovpnMaxDevicesDefault = 5

// ovpnMaxDevicesPerUser resolves the device cap: the seeded default
// when the setting is missing or unparsable. A return value <= 0
// means unlimited.
func (s *Server) ovpnMaxDevicesPerUser() int {
	return atoiDefault(s.st.GetSetting(ovpnMaxDevicesSetting, "5"), ovpnMaxDevicesDefault)
}

// ovpnCA loads the VPN CA, creating it on first use.
func (s *Server) ovpnCA() (*pki.VPNCa, *store.VPNCa, error) {
	var row store.VPNCa
	err := s.st.DB.First(&row, "id = ?", ovpnCAID).Error
	if err == nil {
		ca, err := pki.LoadVPNCa([]byte(row.CertPEM), []byte(s.st.Box.MustOpen(row.KeyEnc)))
		return ca, &row, err
	}
	if !isNotFound(err) {
		return nil, nil, err
	}
	ca, err := pki.NewVPNCa()
	if err != nil {
		return nil, nil, err
	}
	row = store.VPNCa{
		ID:        ovpnCAID,
		CertPEM:   string(ca.CertPEM),
		KeyEnc:    s.st.Box.Seal(string(ca.KeyPEM)),
		CreatedAt: time.Now(),
	}
	if err := s.st.DB.Create(&row).Error; err != nil {
		// A concurrent creator won; reload.
		if err2 := s.st.DB.First(&row, "id = ?", ovpnCAID).Error; err2 != nil {
			return nil, nil, err
		}
		ca, err = pki.LoadVPNCa([]byte(row.CertPEM), []byte(s.st.Box.MustOpen(row.KeyEnc)))
		return ca, &row, err
	}
	return ca, &row, nil
}

func isNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "record not found")
}

// ovpnCRLCombined returns the CRL PEM(s) for every trusted CA (the
// signing CA plus a rotation predecessor), concatenated as openvpn's
// crl-verify accepts.
func (s *Server) ovpnCRLCombined() (string, error) {
	var out strings.Builder
	for _, id := range []string{ovpnCAID, ovpnCAPreviousID} {
		var row store.VPNCa
		if err := s.st.DB.First(&row, "id = ?", id).Error; err != nil {
			continue
		}
		ca, err := pki.LoadVPNCa([]byte(row.CertPEM), []byte(s.st.Box.MustOpen(row.KeyEnc)))
		if err != nil {
			return "", err
		}
		crl, err := s.ovpnCRLFor(ca, &row)
		if err != nil {
			return "", err
		}
		out.WriteString(crl)
	}
	return out.String(), nil
}

// ovpnCRLFor returns one CA's CRL PEM, regenerating the cached list
// only when the revoked set changed or the cache is within two days
// of expiry, so spec bytes stay stable across builds (design §6). The
// two-day margin is what the periodic refresh (runOVPNCRLRefresh)
// relies on: an hourly pass always regenerates well before a CRL on
// a quiet node can lapse. The revoked set is filtered to
// certificates issued by this CA.
func (s *Server) ovpnCRLFor(ca *pki.VPNCa, row *store.VPNCa) (string, error) {
	var all []store.UserOVPNCert
	now := time.Now()
	if err := s.st.DB.Where("revoked_at IS NOT NULL AND expires_at > ?", now).Find(&all).Error; err != nil {
		return "", err
	}
	var certs []store.UserOVPNCert
	for _, c := range all {
		if certIssuedBy(c.CertPEM, ca) {
			certs = append(certs, c)
		}
	}
	serials := make([]string, 0, len(certs))
	entries := make([]x509.RevocationListEntry, 0, len(certs))
	for _, c := range certs {
		serials = append(serials, c.Serial)
		n, _ := new(big.Int).SetString(c.Serial, 16)
		rt := now
		if c.RevokedAt != nil {
			rt = *c.RevokedAt
		}
		entries = append(entries, x509.RevocationListEntry{SerialNumber: n, RevocationTime: rt})
	}
	sort.Strings(serials)
	sum := sha256.Sum256([]byte(strings.Join(serials, ",")))
	hash := hex.EncodeToString(sum[:])
	if row.CRLPEM != "" && row.CRLSetHash == hash && time.Until(row.CRLNextUpdate) > 48*time.Hour {
		return row.CRLPEM, nil
	}
	crl, err := ca.BuildCRL(entries, 7*24*time.Hour)
	if err != nil {
		return "", err
	}
	row.CRLPEM, row.CRLSetHash, row.CRLNextUpdate = string(crl), hash, now.Add(7*24*time.Hour)
	if err := s.st.DB.Model(row).Updates(map[string]any{
		"crl_pem": row.CRLPEM, "crl_set_hash": row.CRLSetHash, "crl_next_update": row.CRLNextUpdate,
	}).Error; err != nil {
		return "", err
	}
	return row.CRLPEM, nil
}

// refreshOVPNCRLs runs one periodic CRL maintenance pass: it lets
// ovpnCRLFor regenerate any trusted CA's cached CRL whose remaining
// validity fell under the refresh margin, and when the CRL bytes
// changed it marks every node hosting an openvpn inbound dirty, so
// the reconciler pushes the fresh list out. Without this pass a CRL
// only ever changed as a side effect of a spec build, and a node
// whose spec stayed untouched for the CRL's whole 7-day life would
// end up verifying clients against an expired list. It reports
// whether any CRL changed.
func (s *Server) refreshOVPNCRLs() bool {
	before := map[string]string{}
	{
		var rows []store.VPNCa
		if err := s.st.DB.Find(&rows).Error; err != nil {
			s.log.Warn("openvpn crl refresh: read CA rows", "err", err)
			return false
		}
		if len(rows) == 0 {
			return false // no VPN CA yet: nothing has ever been issued
		}
		for _, r := range rows {
			before[r.ID] = r.CRLPEM
		}
	}
	if _, err := s.ovpnCRLCombined(); err != nil {
		s.log.Warn("openvpn crl refresh", "err", err)
		return false
	}
	changed := false
	{
		var rows []store.VPNCa
		if err := s.st.DB.Find(&rows).Error; err != nil {
			s.log.Warn("openvpn crl refresh: re-read CA rows", "err", err)
			return false
		}
		for _, r := range rows {
			if old, ok := before[r.ID]; ok && old != r.CRLPEM {
				changed = true
			}
		}
	}
	if !changed {
		return false
	}
	var nodeIDs []string
	if err := s.st.DB.Model(&store.Inbound{}).Where("core = ?", model.CoreOpenVPN).
		Distinct().Pluck("node_id", &nodeIDs).Error; err != nil {
		s.log.Warn("openvpn crl refresh: list nodes", "err", err)
		return true
	}
	if len(nodeIDs) > 0 {
		s.MarkDirty("openvpn crl refresh", nodeIDs...)
	}
	return true
}

// runOVPNCRLRefresh is the hourly CRL maintenance loop. The first
// pass runs a minute after startup so a panel that was down while a
// CRL aged past the refresh margin recovers promptly instead of
// waiting out the first tick.
func (s *Server) runOVPNCRLRefresh(ctx context.Context) {
	delay := time.Minute
	for ctx.Err() == nil {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.refreshOVPNCRLs()
		delay = time.Hour
	}
}

// ovpnServerCert returns the inbound's server certificate, signing a
// fresh one when missing or within 30 days of expiry.
func (s *Server) ovpnServerCert(ca *pki.VPNCa, in *store.Inbound, node *store.Node) (certPEM, keyPEM string, err error) {
	var row store.OVPNServerCert
	err = s.st.DB.First(&row, "inbound_id = ?", in.ID).Error
	if err == nil && time.Until(row.ExpiresAt) > 30*24*time.Hour {
		return row.CertPEM, s.st.Box.MustOpen(row.KeyEnc), nil
	}
	if err != nil && !isNotFound(err) {
		return "", "", err
	}
	m := s.toModelInbound(in)
	var dnsNames []string
	var ips []net.IP
	seen := map[string]bool{}
	add := func(h string) {
		h = strings.TrimSpace(h)
		if h == "" || seen[h] {
			return
		}
		seen[h] = true
		if ip := net.ParseIP(h); ip != nil {
			ips = append(ips, ip)
		} else {
			dnsNames = append(dnsNames, h)
		}
	}
	add(m.Security.ServerName)
	add(node.Domain)
	add(node.Address)
	cn := node.Name
	if len(dnsNames) > 0 {
		cn = dnsNames[0]
	} else if len(ips) > 0 {
		cn = ips[0].String()
	}
	cert, key, serial, err := ca.SignServerCert(cn, dnsNames, ips, ovpnCertValidityDays)
	if err != nil {
		return "", "", err
	}
	row = store.OVPNServerCert{
		InboundID: in.ID,
		Serial:    fmt.Sprintf("%x", serial),
		CertPEM:   string(cert),
		KeyEnc:    s.st.Box.Seal(string(key)),
		ExpiresAt: time.Now().Add(ovpnCertValidityDays * 24 * time.Hour),
		UpdatedAt: time.Now(),
	}
	if err := s.st.DB.Save(&row).Error; err != nil {
		return "", "", err
	}
	return row.CertPEM, string(key), nil
}

// activeOVPNCert returns the user's live certificate row for the
// DEFAULT device (DeviceID ""), if any. Callers that historically
// meant "the user's certificate" keep meaning the default device —
// never an arbitrary device row (design openvpn-devices §10).
func (s *Server) activeOVPNCert(userID string) (*store.UserOVPNCert, error) {
	return s.activeOVPNCertForDevice(userID, "")
}

// activeOVPNCertForDevice returns the user's live certificate row
// for one device, if any.
func (s *Server) activeOVPNCertForDevice(userID, deviceID string) (*store.UserOVPNCert, error) {
	var row store.UserOVPNCert
	err := s.st.DB.Where("user_id = ? AND device_id = ? AND revoked_at IS NULL AND expires_at > ?", userID, deviceID, time.Now()).
		Order("issued_at DESC").First(&row).Error
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// activeOVPNCerts returns every live certificate row of the user —
// one per device — default device first, then by DeviceID, so spec
// expansion is deterministic.
func (s *Server) activeOVPNCerts(userID string) ([]store.UserOVPNCert, error) {
	var rows []store.UserOVPNCert
	err := s.st.DB.Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?", userID, time.Now()).
		Order("device_id ASC, issued_at ASC").Find(&rows).Error
	return rows, err
}

// activeOVPNCertByID returns the live certificate row with this row
// ID belonging to the user, if any.
func (s *Server) activeOVPNCertByID(userID, certID string) (*store.UserOVPNCert, error) {
	var row store.UserOVPNCert
	err := s.st.DB.Where("id = ? AND user_id = ? AND revoked_at IS NULL AND expires_at > ?", certID, userID, time.Now()).
		First(&row).Error
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// ovpnDeviceIDRe is the shape of a generated DeviceID: 8 lowercase
// hex characters (pki.Hex(4)).
var ovpnDeviceIDRe = regexp.MustCompile(`^[0-9a-f]{8}$`)

// ovpnCertCN is the certificate CommonName for one device: the bare
// VPN username for the default device, username + "~" + DeviceID
// for a named device (design openvpn-devices D1).
func ovpnCertCN(vpnUsername, deviceID string) string {
	if deviceID == "" {
		return vpnUsername
	}
	return vpnUsername + "~" + deviceID
}

// ovpnDeviceCount counts the user's current devices: the distinct
// DeviceIDs among their live (unrevoked, unexpired) certificates —
// the cap accounting of design openvpn-devices D4.
func (s *Server) ovpnDeviceCount(userID string) (int, error) {
	rows, err := s.activeOVPNCerts(userID)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.DeviceID] = true
	}
	return len(seen), nil
}

// newOVPNDeviceID mints a fresh 8-lowercase-hex DeviceID for the
// user, re-rolling on collision with any certificate row the user
// has ever held (a retired DeviceID is never reused, design §2.1).
func (s *Server) newOVPNDeviceID(userID string) (string, error) {
	for i := 0; i < 16; i++ {
		id := pki.Hex(4)
		var n int64
		if err := s.st.DB.Model(&store.UserOVPNCert{}).
			Where("user_id = ? AND device_id = ?", userID, id).Count(&n).Error; err != nil {
			return "", err
		}
		if n == 0 {
			return id, nil
		}
	}
	return "", fmt.Errorf("生成设备 ID 多次碰撞，请重试")
}

// issueOVPNCert signs the user's DEFAULT-device client certificate
// (CN = VPN username) and generates its tls-crypt client key
// material. Kept for the pre-device callers (portal auto-issue,
// exports, batch ops): they all act on the default device.
func (s *Server) issueOVPNCert(u *store.User) (*store.UserOVPNCert, error) {
	return s.issueOVPNCertForDevice(u, "", "")
}

// issueOVPNDeviceCert signs a certificate for a NEW device of the
// user: a fresh DeviceID is generated and the CN becomes
// username + "~" + DeviceID. The device cap is enforced.
func (s *Server) issueOVPNDeviceCert(u *store.User, deviceName string) (*store.UserOVPNCert, error) {
	deviceID, err := s.newOVPNDeviceID(u.ID)
	if err != nil {
		return nil, err
	}
	return s.issueOVPNCertForDevice(u, deviceID, deviceName)
}

// issueOVPNCertForDevice signs a client certificate for one device
// of the user. Issuing for a device that already holds a live
// certificate is refused (revoke or reissue instead); issuing for a
// device with no live certificate counts as a new device and is
// checked against ovpn_max_devices_per_user (<= 0 = unlimited).
func (s *Server) issueOVPNCertForDevice(u *store.User, deviceID, deviceName string) (*store.UserOVPNCert, error) {
	if u.VPNUsername == "" {
		return nil, fmt.Errorf("用户尚未设置 VPN 用户名，无法签发 OpenVPN 证书")
	}
	if strings.Contains(u.VPNUsername, "~") {
		// "~" is the device separator in certificate CNs; a username
		// carrying it would make CNs ambiguous (design §2.2).
		return nil, fmt.Errorf("VPN 用户名不得包含 ~，无法签发 OpenVPN 证书")
	}
	if active, err := s.activeOVPNCertForDevice(u.ID, deviceID); err != nil {
		return nil, err
	} else if active != nil {
		return nil, fmt.Errorf("该设备已有有效证书（序列号 %s），请先吊销或使用重签", active.Serial)
	}
	if cap := s.ovpnMaxDevicesPerUser(); cap > 0 {
		count, err := s.ovpnDeviceCount(u.ID)
		if err != nil {
			return nil, err
		}
		if count >= cap {
			return nil, fmt.Errorf("该用户已达 OpenVPN 设备上限 %d 台（当前 %d 台有效设备），无法再签发新设备证书", cap, count)
		}
	}
	ca, _, err := s.ovpnCA()
	if err != nil {
		return nil, err
	}
	cert, key, serial, err := ca.SignClientCert(ovpnCertCN(u.VPNUsername, deviceID), ovpnCertValidityDays)
	if err != nil {
		return nil, err
	}
	kc, err := pki.TLSCryptClientKeyMaterial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	row := &store.UserOVPNCert{
		ID:             store.NewID(),
		UserID:         u.ID,
		DeviceID:       deviceID,
		DeviceName:     strings.TrimSpace(deviceName),
		Serial:         fmt.Sprintf("%x", serial),
		CertPEM:        string(cert),
		KeyEnc:         s.st.Box.Seal(string(key)),
		TLSCryptKeyEnc: s.st.Box.Seal(string(kc)),
		IssuedAt:       now,
		ExpiresAt:      now.Add(ovpnCertValidityDays * 24 * time.Hour),
	}
	if err := s.st.DB.Create(row).Error; err != nil {
		return nil, err
	}
	return row, nil
}

// reissueOVPNCertForDevice revokes the device's live certificate
// (when one exists) and signs a fresh one with the SAME DeviceID,
// CN and device name, so the device's pinned static IP and group
// networking — keyed by (user, device, inbound), not by cert row —
// survive untouched. Other devices are not affected.
func (s *Server) reissueOVPNCertForDevice(u *store.User, deviceID string) (*store.UserOVPNCert, error) {
	name := ""
	if active, err := s.activeOVPNCertForDevice(u.ID, deviceID); err != nil {
		return nil, err
	} else if active != nil {
		name = active.DeviceName
		if _, err := s.revokeOVPNCertRow(active); err != nil {
			return nil, err
		}
	} else {
		// No live cert for this device: keep a retired row's name
		// when reissuing a known device.
		var prev store.UserOVPNCert
		if err := s.st.DB.Where("user_id = ? AND device_id = ?", u.ID, deviceID).
			Order("issued_at DESC").First(&prev).Error; err == nil {
			name = prev.DeviceName
		}
	}
	return s.issueOVPNCertForDevice(u, deviceID, name)
}

// revokeOVPNCertRow revokes one certificate row (the CRL picks it
// up on the next spec build).
func (s *Server) revokeOVPNCertRow(row *store.UserOVPNCert) (*store.UserOVPNCert, error) {
	now := time.Now()
	row.RevokedAt = &now
	if err := s.st.DB.Model(row).Update("revoked_at", now).Error; err != nil {
		return nil, err
	}
	return row, nil
}

// revokeDeviceCertAndRelease revokes a device's live certificate
// and releases the static tunnel addresses pinned to that device
// (the OVPNStaticIP rows keyed user × device, across every
// inbound), so a revoked device's addresses return to the pool
// instead of leaking for the life of the row. The group-networking
// config riding on those rows belongs to the device and goes with
// it. Deliberate reissue does NOT come through here: it retires the
// old row via revokeOVPNCertRow and keeps the device's address.
func (s *Server) revokeDeviceCertAndRelease(row *store.UserOVPNCert) (*store.UserOVPNCert, error) {
	now := time.Now()
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(row).Update("revoked_at", now).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ? AND device_id = ?", row.UserID, row.DeviceID).
			Delete(&store.OVPNStaticIP{}).Error
	})
	if err != nil {
		return nil, err
	}
	row.RevokedAt = &now
	return row, nil
}

// revokeOVPNCert revokes the user's live DEFAULT-device certificate.
func (s *Server) revokeOVPNCert(u *store.User) (*store.UserOVPNCert, error) {
	return s.revokeOVPNCertForDevice(u, "")
}

// revokeOVPNCertForDevice revokes only this device's live
// certificate; the user's other devices keep working.
func (s *Server) revokeOVPNCertForDevice(u *store.User, deviceID string) (*store.UserOVPNCert, error) {
	active, err := s.activeOVPNCertForDevice(u.ID, deviceID)
	if err != nil {
		return nil, err
	}
	if active == nil {
		return nil, fmt.Errorf("该设备没有可吊销的有效证书")
	}
	return s.revokeDeviceCertAndRelease(active)
}

// revokeOVPNCertByID revokes the live certificate row with this ID,
// provided it belongs to the user.
func (s *Server) revokeOVPNCertByID(u *store.User, certID string) (*store.UserOVPNCert, error) {
	active, err := s.activeOVPNCertByID(u.ID, certID)
	if err != nil {
		return nil, err
	}
	if active == nil {
		return nil, fmt.Errorf("该用户没有这张可吊销的有效证书")
	}
	return s.revokeDeviceCertAndRelease(active)
}

func ovpnCertView(row *store.UserOVPNCert) gin.H {
	return gin.H{
		"id":     row.ID,
		"serial": row.Serial, "issuedAt": row.IssuedAt, "expiresAt": row.ExpiresAt,
		"revokedAt": row.RevokedAt, "deviceId": row.DeviceID, "deviceName": row.DeviceName,
	}
}

// renameOVPNDevice sets the display name of one device of the user.
// The name is presentation only — it never enters the certificate
// CN (design openvpn-devices §2.1) — so renaming touches no
// certificate material: every row of the device is updated (the
// live row drives the UI, retired rows keep the name for a later
// reissue, which reads it back). An unknown device is an error.
func (s *Server) renameOVPNDevice(userID, deviceID, name string) error {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 128 {
		return fmt.Errorf("设备名过长（最多 128 个字符）")
	}
	res := s.st.DB.Model(&store.UserOVPNCert{}).
		Where("user_id = ? AND device_id = ?", userID, deviceID).
		Update("device_name", name)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("该用户没有这台设备")
	}
	return nil
}

// renameOVPNDeviceHandler is PUT /users/:id/ovpn-cert/device-name
// {deviceId, deviceName}: the admin drawer's per-device rename.
func (s *Server) renameOVPNDeviceHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var req struct {
		DeviceID   string `json:"deviceId"`
		DeviceName string `json:"deviceName"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID != "" && !ovpnDeviceIDRe.MatchString(deviceID) {
		badRequest(c, fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", deviceID))
		return
	}
	if err := s.renameOVPNDevice(u.ID, deviceID, req.DeviceName); err != nil {
		badRequest(c, err)
		return
	}
	detail := "设备 " + deviceID
	if deviceID == "" {
		detail = "默认设备"
	}
	s.auditCtx(c, "user.ovpn_device_rename", u.Username, detail+" 改名为 "+strings.TrimSpace(req.DeviceName))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ovpnCertTarget carries the optional device selectors of the
// admin cert handlers (JSON body or query string). With none set,
// the handlers act on the default device exactly as before the
// device dimension existed; certId / deviceId select one device,
// and deviceName / newDevice on issue requests a brand-new device.
type ovpnCertTarget struct {
	CertID     string  `json:"certId"`
	DeviceID   *string `json:"deviceId"`
	DeviceName *string `json:"deviceName"`
	NewDevice  bool    `json:"newDevice"`
}

func parseOVPNCertTarget(c *gin.Context) (ovpnCertTarget, bool) {
	var t ovpnCertTarget
	if c.Request != nil && c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&t); err != nil && err != io.EOF {
			badRequest(c, err)
			return t, false
		}
	}
	if v := c.Query("certId"); v != "" {
		t.CertID = v
	}
	if v, ok := c.GetQuery("deviceId"); ok {
		t.DeviceID = &v
	}
	if v, ok := c.GetQuery("deviceName"); ok {
		t.DeviceName = &v
	}
	if v := c.Query("newDevice"); v == "1" || v == "true" {
		t.NewDevice = true
	}
	return t, true
}

// deviceID resolves the target's device: an explicit deviceId wins,
// then the device of the cert row certId names (any state — a
// revoked row still identifies its device for reissue).
func (s *Server) ovpnTargetDeviceID(u *store.User, t ovpnCertTarget) (string, error) {
	if t.DeviceID != nil {
		id := strings.TrimSpace(*t.DeviceID)
		if id != "" && !ovpnDeviceIDRe.MatchString(id) {
			return "", fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", id)
		}
		return id, nil
	}
	if t.CertID != "" {
		var row store.UserOVPNCert
		if err := s.st.DB.Where("id = ? AND user_id = ?", t.CertID, u.ID).First(&row).Error; err != nil {
			if isNotFound(err) {
				return "", fmt.Errorf("该用户没有这张证书")
			}
			return "", err
		}
		return row.DeviceID, nil
	}
	return "", nil
}

func (s *Server) issueOVPNCertHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	t, ok := parseOVPNCertTarget(c)
	if !ok {
		return
	}
	var row *store.UserOVPNCert
	var err error
	switch {
	case t.NewDevice || t.DeviceName != nil:
		name := ""
		if t.DeviceName != nil {
			name = *t.DeviceName
		}
		row, err = s.issueOVPNDeviceCert(&u, name)
	case t.CertID != "" || t.DeviceID != nil:
		var deviceID string
		deviceID, err = s.ovpnTargetDeviceID(&u, t)
		if err == nil {
			row, err = s.issueOVPNCertForDevice(&u, deviceID, "")
		}
	default:
		row, err = s.issueOVPNCert(&u)
	}
	if err != nil {
		badRequest(c, err)
		return
	}
	detail := "序列号 " + row.Serial
	if row.DeviceID != "" {
		detail += "，设备 " + row.DeviceID
	}
	s.auditCtx(c, "user.ovpn_cert_issue", u.Username, detail)
	c.JSON(http.StatusOK, gin.H{"ovpnCert": ovpnCertView(row)})
}

func (s *Server) reissueOVPNCertHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	t, ok := parseOVPNCertTarget(c)
	if !ok {
		return
	}
	deviceID, err := s.ovpnTargetDeviceID(&u, t)
	if err != nil {
		badRequest(c, err)
		return
	}
	had, err := s.activeOVPNCertForDevice(u.ID, deviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	row, err := s.reissueOVPNCertForDevice(&u, deviceID)
	if err != nil {
		if had == nil {
			badRequest(c, err)
		} else {
			serverError(c, err)
		}
		return
	}
	if had == nil {
		// No live cert: reissue degraded to a plain issue.
		s.auditCtx(c, "user.ovpn_cert_issue", u.Username, "重签（此前无有效证书）")
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	detail := "新序列号 " + row.Serial
	if row.DeviceID != "" {
		detail += "，设备 " + row.DeviceID
	}
	s.auditCtx(c, "user.ovpn_cert_reissue", u.Username, detail)
	c.JSON(http.StatusOK, gin.H{"ovpnCert": ovpnCertView(row)})
}

func (s *Server) revokeOVPNCertHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	t, ok := parseOVPNCertTarget(c)
	if !ok {
		return
	}
	var row *store.UserOVPNCert
	var err error
	if t.CertID != "" {
		row, err = s.revokeOVPNCertByID(&u, t.CertID)
	} else {
		var deviceID string
		deviceID, err = s.ovpnTargetDeviceID(&u, t)
		if err == nil {
			row, err = s.revokeOVPNCertForDevice(&u, deviceID)
		}
	}
	if err != nil {
		badRequest(c, err)
		return
	}
	detail := "序列号 " + row.Serial
	if row.DeviceID != "" {
		detail += "，设备 " + row.DeviceID
	}
	s.auditCtx(c, "user.ovpn_cert_revoke", u.Username, detail)
	c.JSON(http.StatusOK, gin.H{"ovpnCert": ovpnCertView(row)})
}

// getOVPNCertHandler reports the user's current certificate state
// for the admin drawer (batch 3 renders it; the API lands in batch 1).
func (s *Server) getOVPNCertHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	active, err := s.activeOVPNCert(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	// Batch 2: the drawer renders the full device list, so the same
	// endpoint also returns every certificate row of the user (all
	// devices, all states, newest first per device) as ovpnCerts.
	var rows []store.UserOVPNCert
	if err := s.st.DB.Where("user_id = ?", u.ID).
		Order("device_id ASC, issued_at DESC").Find(&rows).Error; err != nil {
		serverError(c, err)
		return
	}
	views := make([]gin.H, 0, len(rows))
	now := time.Now()
	for i := range rows {
		v := ovpnCertView(&rows[i])
		v["status"] = ovpnCertStatus(&rows[i], now)
		views = append(views, v)
	}
	if active == nil {
		c.JSON(http.StatusOK, gin.H{"ovpnCert": nil, "ovpnCerts": views})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ovpnCert": ovpnCertView(active), "ovpnCerts": views})
}

// hasOpenVPNInbound reports whether any of the node's inbounds uses
// the openvpn core (so BuildSpec knows to load certificate state).
func hasOpenVPNInbound(ins []store.Inbound) bool {
	for i := range ins {
		if ins[i].Core == model.CoreOpenVPN {
			return true
		}
	}
	return false
}

// ovpnCNRef is one live certificate's identity as resolved from
// its CN: the owning user and the certificate row itself (which
// carries the DeviceID). Resolution is always this exact-match
// table lookup over certificate rows — a CN is never split apart
// to recover identity (design openvpn-devices §2.3), and a CN with
// no live row here is an unknown identity, fail-closed.
type ovpnCNRef struct {
	UserID string
	Cert   *store.UserOVPNCert
}

// activeOVPNCNs maps every live OpenVPN certificate's CommonName to
// its (user, cert) pair — one entry per device certificate, so a
// user with three devices contributes three CNs, all pointing at
// the same user ID (the adapter's CN -> user metering map expands
// the same way, design openvpn-devices D6).
func (s *Server) activeOVPNCNs() (map[string]ovpnCNRef, error) {
	var rows []store.UserOVPNCert
	if err := s.st.DB.Where("revoked_at IS NULL AND expires_at > ?", time.Now()).
		Order("device_id ASC, issued_at ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]ovpnCNRef{}
	for i := range rows {
		if cn := certCN(rows[i].CertPEM); cn != "" {
			if _, dup := out[cn]; !dup {
				out[cn] = ovpnCNRef{UserID: rows[i].UserID, Cert: &rows[i]}
			}
		}
	}
	return out, nil
}

// activeOVPNCertsByUser groups activeOVPNCNs by user: user ID ->
// its live device certificates' refs, default device first.
func activeOVPNCertsByUser(cns map[string]ovpnCNRef) map[string][]ovpnCNRef {
	out := map[string][]ovpnCNRef{}
	// Deterministic order: default-device CNs (no "~" suffix is NOT
	// how we tell — the cert row's DeviceID is) first, then by CN.
	keys := make([]string, 0, len(cns))
	for cn := range cns {
		keys = append(keys, cn)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := cns[keys[i]], cns[keys[j]]
		if a.Cert.DeviceID != b.Cert.DeviceID {
			return a.Cert.DeviceID < b.Cert.DeviceID
		}
		return keys[i] < keys[j]
	})
	for _, cn := range keys {
		ref := cns[cn]
		out[ref.UserID] = append(out[ref.UserID], ref)
	}
	return out
}

// certCN extracts the CommonName from a PEM certificate.
func certCN(certPEM string) string {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	return cert.Subject.CommonName
}

// certIssuedBy reports whether a PEM certificate was issued by ca.
func certIssuedBy(certPEM string, ca *pki.VPNCa) bool {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	return err == nil && cert.Issuer.String() == ca.Cert.Subject.String() && cert.CheckSignatureFrom(ca.Cert) == nil
}

// --- CA rotation (design §5: parallel-trust transition) ---

// rotateVPNCa starts a rotation: the current CA becomes the trusted
// predecessor and a fresh CA takes over signing. Refused while a
// predecessor is still trusted — retire it first.
func (s *Server) rotateVPNCa() error {
	var prev store.VPNCa
	if err := s.st.DB.First(&prev, "id = ?", ovpnCAPreviousID).Error; err == nil {
		return fmt.Errorf("已有一个轮换中的旧 CA，请先退役旧 CA 再再次轮换")
	}
	_, cur, err := s.ovpnCA()
	if err != nil {
		return err
	}
	old := *cur
	old.ID = ovpnCAPreviousID
	if err := s.st.DB.Create(&old).Error; err != nil {
		return err
	}
	ca, err := pki.NewVPNCa()
	if err != nil {
		return err
	}
	cur.CertPEM = string(ca.CertPEM)
	cur.KeyEnc = s.st.Box.Seal(string(ca.KeyPEM))
	cur.CreatedAt = time.Now()
	cur.CRLPEM, cur.CRLSetHash, cur.CRLNextUpdate = "", "", time.Time{}
	return s.st.DB.Save(cur).Error
}

// retirePreviousVPNCa ends a rotation transition: the old CA leaves
// the trust bundle, and clients still holding its certificates must
// re-download profiles (their certs stop verifying at the next spec
// push).
func (s *Server) retirePreviousVPNCa() error {
	return s.st.DB.Delete(&store.VPNCa{}, "id = ?", ovpnCAPreviousID).Error
}

func (s *Server) vpnCAInfoHandler(c *gin.Context) {
	ca, row, err := s.ovpnCA()
	if err != nil {
		serverError(c, err)
		return
	}
	var active, revoked int64
	s.st.DB.Model(&store.UserOVPNCert{}).Where("revoked_at IS NULL AND expires_at > ?", time.Now()).Count(&active)
	s.st.DB.Model(&store.UserOVPNCert{}).Where("revoked_at IS NOT NULL", time.Now()).Count(&revoked)
	out := gin.H{
		"fingerprint":  pki.Fingerprint(ca.Cert.Raw),
		"createdAt":    row.CreatedAt,
		"expiresAt":    ca.Cert.NotAfter,
		"activeCerts":  active,
		"revokedCerts": revoked,
	}
	var prev store.VPNCa
	if err := s.st.DB.First(&prev, "id = ?", ovpnCAPreviousID).Error; err == nil {
		prevCa, err := pki.LoadVPNCa([]byte(prev.CertPEM), []byte(s.st.Box.MustOpen(prev.KeyEnc)))
		if err == nil {
			out["previous"] = gin.H{"fingerprint": pki.Fingerprint(prevCa.Cert.Raw), "expiresAt": prevCa.Cert.NotAfter}
		}
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) vpnCARotateHandler(c *gin.Context) {
	if err := s.rotateVPNCa(); err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "settings.vpn_ca_rotate", "", "新 CA 已接管签发，旧 CA 进入并行信任")
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) vpnCARetireHandler(c *gin.Context) {
	if err := s.retirePreviousVPNCa(); err != nil {
		serverError(c, err)
		return
	}
	s.auditCtx(c, "settings.vpn_ca_retire", "", "旧 CA 已退出信任")
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ovpnStaticIPFor returns one device's fixed tunnel address on an
// inbound — the row keyed (userID, deviceID, inboundID), design
// openvpn-devices D2 — allocating the lowest free pool host address
// on first use. The server itself owns the first host address;
// allocations start at the second and are never reused while their
// row exists, so a device's address is stable across rebuilds and
// cert reissues (which keep the DeviceID).
func (s *Server) ovpnStaticIPFor(userID, deviceID, inboundID, poolCIDR string) (string, error) {
	var row store.OVPNStaticIP
	// A row may already exist carrying only group-networking config
	// (subnets / push options) with no address allocated yet; such a
	// row falls through to allocation and is updated in place.
	haveRow := false
	if err := s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?", userID, deviceID, inboundID).Error; err == nil {
		if row.IP != "" {
			return row.IP, nil
		}
		haveRow = true
	}
	_, ipnet, err := net.ParseCIDR(poolCIDR)
	if err != nil {
		return "", fmt.Errorf("地址池 %q 无效", poolCIDR)
	}
	base := ipnet.IP.Mask(ipnet.Mask)
	ones, bits := ipnet.Mask.Size()
	if bits != 32 {
		return "", fmt.Errorf("静态 IP 只支持 IPv4 地址池")
	}
	size := 1 << (bits - ones)
	var rows []store.OVPNStaticIP
	if err := s.st.DB.Where("inbound_id = ?", inboundID).Find(&rows).Error; err != nil {
		return "", err
	}
	used := map[string]bool{}
	for _, r := range rows {
		used[r.IP] = true
	}
	for i := 2; i < size-1; i++ { // .0 network, .1 server, last = broadcast
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, binary.BigEndian.Uint32(base)+uint32(i))
		if !used[ip.String()] {
			if haveRow {
				// Config-only row: fill in the address, keep the
				// group-networking fields untouched. A keyed update,
				// not Save: the row's DeviceID is "" (the default
				// device), and GORM's Save treats a composite key
				// with a zero component as unset and inserts,
				// colliding with the very row being updated.
				if err := s.st.DB.Model(&store.OVPNStaticIP{}).
					Where("user_id = ? AND device_id = ? AND inbound_id = ?", row.UserID, row.DeviceID, row.InboundID).
					Update("ip", ip.String()).Error; err != nil {
					return "", err
				}
				return ip.String(), nil
			}
			row = store.OVPNStaticIP{UserID: userID, DeviceID: deviceID, InboundID: inboundID, IP: ip.String(), CreatedAt: time.Now()}
			if err := s.st.DB.Create(&row).Error; err != nil {
				// Lost a race: whoever won owns an address; re-read ours.
				if err2 := s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?", userID, deviceID, inboundID).Error; err2 == nil {
					return row.IP, nil
				}
				return "", err
			}
			return row.IP, nil
		}
	}
	return "", fmt.Errorf("地址池 %s 已无可用静态地址", poolCIDR)
}
