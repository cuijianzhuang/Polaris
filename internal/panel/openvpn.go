package panel

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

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
// value means unlimited. Batch 0 only registers the setting — the
// issuance path starts enforcing it in batch 1.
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

// activeOVPNCert returns the user's live certificate row, if any.
func (s *Server) activeOVPNCert(userID string) (*store.UserOVPNCert, error) {
	var row store.UserOVPNCert
	err := s.st.DB.Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?", userID, time.Now()).
		Order("issued_at DESC").First(&row).Error
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// issueOVPNCert signs a client certificate for the user (CN = VPN
// username) and generates their tls-crypt client key material.
func (s *Server) issueOVPNCert(u *store.User) (*store.UserOVPNCert, error) {
	if u.VPNUsername == "" {
		return nil, fmt.Errorf("用户尚未设置 VPN 用户名，无法签发 OpenVPN 证书")
	}
	if active, err := s.activeOVPNCert(u.ID); err != nil {
		return nil, err
	} else if active != nil {
		return nil, fmt.Errorf("该用户已有有效证书（序列号 %s），请先吊销或使用重签", active.Serial)
	}
	ca, _, err := s.ovpnCA()
	if err != nil {
		return nil, err
	}
	cert, key, serial, err := ca.SignClientCert(u.VPNUsername, ovpnCertValidityDays)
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

// revokeOVPNCert revokes the user's live certificate (the CRL picks
// it up on the next spec build).
func (s *Server) revokeOVPNCert(u *store.User) (*store.UserOVPNCert, error) {
	active, err := s.activeOVPNCert(u.ID)
	if err != nil {
		return nil, err
	}
	if active == nil {
		return nil, fmt.Errorf("该用户没有可吊销的有效证书")
	}
	now := time.Now()
	active.RevokedAt = &now
	if err := s.st.DB.Model(active).Update("revoked_at", now).Error; err != nil {
		return nil, err
	}
	return active, nil
}

func ovpnCertView(row *store.UserOVPNCert) gin.H {
	return gin.H{
		"serial": row.Serial, "issuedAt": row.IssuedAt, "expiresAt": row.ExpiresAt,
		"revokedAt": row.RevokedAt, "deviceId": row.DeviceID, "deviceName": row.DeviceName,
	}
}

func (s *Server) issueOVPNCertHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	row, err := s.issueOVPNCert(&u)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "user.ovpn_cert_issue", u.Username, "序列号 "+row.Serial)
	c.JSON(http.StatusOK, gin.H{"ovpnCert": ovpnCertView(row)})
}

func (s *Server) reissueOVPNCertHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	if _, err := s.revokeOVPNCert(&u); err != nil {
		// No live cert: reissue degrades to a plain issue.
		if _, err2 := s.issueOVPNCert(&u); err2 != nil {
			badRequest(c, err2)
			return
		}
		s.auditCtx(c, "user.ovpn_cert_issue", u.Username, "重签（此前无有效证书）")
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	row, err := s.issueOVPNCert(&u)
	if err != nil {
		serverError(c, err)
		return
	}
	s.auditCtx(c, "user.ovpn_cert_reissue", u.Username, "新序列号 "+row.Serial)
	c.JSON(http.StatusOK, gin.H{"ovpnCert": ovpnCertView(row)})
}

func (s *Server) revokeOVPNCertHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	row, err := s.revokeOVPNCert(&u)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "user.ovpn_cert_revoke", u.Username, "序列号 "+row.Serial)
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
	if active == nil {
		c.JSON(http.StatusOK, gin.H{"ovpnCert": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ovpnCert": ovpnCertView(active)})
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

// activeOVPNCNs maps user IDs to the CommonName of their live
// OpenVPN certificate (the CN is the identity the daemon reports).
func (s *Server) activeOVPNCNs() (map[string]string, error) {
	var rows []store.UserOVPNCert
	if err := s.st.DB.Where("revoked_at IS NULL AND expires_at > ?", time.Now()).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		if _, done := out[r.UserID]; done {
			continue
		}
		if cn := certCN(r.CertPEM); cn != "" {
			out[r.UserID] = cn
		}
	}
	return out, nil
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

// ovpnStaticIPFor returns the user's fixed tunnel address on an
// inbound, allocating the lowest free pool host address on first
// use. The server itself owns the first host address; allocations
// start at the second and are never reused while their row exists,
// so a user's address is stable across rebuilds and cert reissues.
func (s *Server) ovpnStaticIPFor(userID, inboundID, poolCIDR string) (string, error) {
	var row store.OVPNStaticIP
	// A row may already exist carrying only group-networking config
	// (subnets / push options) with no address allocated yet; such a
	// row falls through to allocation and is updated in place.
	haveRow := false
	if err := s.st.DB.First(&row, "user_id = ? AND inbound_id = ?", userID, inboundID).Error; err == nil {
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
			row = store.OVPNStaticIP{UserID: userID, InboundID: inboundID, IP: ip.String(), CreatedAt: time.Now()}
			if err := s.st.DB.Create(&row).Error; err != nil {
				// Lost a race: whoever won owns an address; re-read ours.
				if err2 := s.st.DB.First(&row, "user_id = ? AND inbound_id = ?", userID, inboundID).Error; err2 == nil {
					return row.IP, nil
				}
				return "", err
			}
			return row.IP, nil
		}
	}
	return "", fmt.Errorf("地址池 %s 已无可用静态地址", poolCIDR)
}
