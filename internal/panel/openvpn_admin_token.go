package panel

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Admin-issued one-time OpenVPN download links (roster follow-up to
// the portal QR scheme of portal_vpn_qr.go). The certificate roster
// deliberately had no .ovpn hand-out of its own; this endpoint lets
// a full administrator mint the SAME one-time token a user would
// mint for themselves — same store row, same 5-minute TTL, same
// anonymous download endpoint, same reissue-voids-previous rule —
// and hands the plaintext URL to the admin exactly once so they can
// forward it to the user out of band. Only the token's SHA-256 is
// stored, so the URL cannot be recovered afterwards, by anyone:
// closing the dialog loses it, and the remedy is minting a fresh
// link (which voids the lost one). Because the link is a live
// single-use credential for someone else's profile, every mint is
// audited with the acting admin, the target user and the inbound;
// consumption is audited by the shared download path
// (user.ovpn_token_download, with the downloader's IP).

// issueOVPNAdminTokenLinkHandler is POST /openvpn/certs/token-link
// {userId, inboundId, certId}: certId is the roster row's
// certificate, binding the link to that device exactly like the
// per-device QR code; it may be omitted for the default device.
// The route sits in the admin group alongside the other roster
// mutations, which the role guard already restricts to full
// administrators (a read-only staff role gets 403, a member or an
// anonymous caller never reaches the handler).
func (s *Server) issueOVPNAdminTokenLinkHandler(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req struct {
		UserID    string `json:"userId"`
		InboundID string `json:"inboundId"`
		CertID    string `json:"certId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	req.UserID, req.InboundID, req.CertID = strings.TrimSpace(req.UserID), strings.TrimSpace(req.InboundID), strings.TrimSpace(req.CertID)
	if req.UserID == "" || req.InboundID == "" {
		badRequest(c, fmt.Errorf("userId 与 inboundId 必填"))
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", req.UserID).Error; err != nil {
		dbError(c, err)
		return
	}
	// Entitlement is re-checked with the exact gate the self-service
	// issue and the download itself use: an admin cannot mint a link
	// for an inbound the user may not use.
	in, status, msg, err := s.resolveOVPNInbound(&u, req.InboundID)
	if err != nil {
		serverError(c, err)
		return
	}
	if status != 0 {
		c.AbortWithStatusJSON(status, gin.H{"error": msg})
		return
	}
	// A cert-bound link serves exactly that device's profile; a
	// revoked, expired or foreign certificate is a dead end here,
	// not a silent fall-back to the default device.
	certID := ""
	if req.CertID != "" {
		cert, err := s.activeOVPNCertByID(u.ID, req.CertID)
		if err != nil {
			serverError(c, err)
			return
		}
		if cert == nil {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "这台设备的证书已失效，无法生成下载链接"})
			return
		}
		certID = cert.ID
	}
	tok, expires, err := s.mintOVPNProfileToken(u.ID, in.ID, certID)
	if err != nil {
		serverError(c, err)
		return
	}
	detail := "入站 " + in.Tag
	if certID != "" {
		detail += "，证书 " + certID
	}
	s.auditCtx(c, "user.ovpn_token_issue_admin", u.Username, detail)
	c.JSON(http.StatusOK, gin.H{
		"url":        s.portalURL() + "/vpn/ovpn-dl/" + tok,
		"expiresAt":  expires,
		"username":   u.Username,
		"inboundId":  in.ID,
		"inboundTag": in.Tag,
	})
}
