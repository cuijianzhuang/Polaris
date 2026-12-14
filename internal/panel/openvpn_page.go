package panel

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/netip"
	"sort"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN module page data (admin console /openvpn): the certificate
// roster across all users. CA state and rotation stay on the existing
// /settings/vpn-ca endpoints; per-user issue / reissue / revoke stay
// on /users/:id/ovpn-cert. This endpoint only aggregates what the
// module page renders.

// certTimes extracts NotBefore / NotAfter from a PEM certificate,
// falling back to the row's issued / expiry stamps when the PEM does
// not parse.
func certTimes(row *store.UserOVPNCert) (time.Time, time.Time) {
	nb, na := row.IssuedAt, row.ExpiresAt
	if block, _ := pem.Decode([]byte(row.CertPEM)); block != nil {
		if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
			nb, na = cert.NotBefore, cert.NotAfter
		}
	}
	return nb, na
}

func ovpnCertStatus(row *store.UserOVPNCert, now time.Time) string {
	if row.RevokedAt != nil {
		return "revoked"
	}
	if !row.ExpiresAt.After(now) {
		return "expired"
	}
	return "active"
}

// listOVPNSessionsHandler returns the OpenVPN connections live right
// now. The panel has no per-connection feed from the daemons: sessions
// are derived from the agent online-IP reports held in shared state,
// where the openvpn adapter contributes tunnel addresses — a user
// reported on an inbound's node with an address inside the inbound's
// pool is connected to that inbound. The reports carry a last-seen
// stamp per address, refreshed every report cycle, so a session
// exposes when it was last confirmed, not when it connected.
func (s *Server) listOVPNSessionsHandler(c *gin.Context) {
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreOpenVPN).Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	out := make([]gin.H, 0)
	if len(ins) == 0 {
		c.JSON(http.StatusOK, out)
		return
	}
	inIDs := make([]string, len(ins))
	for i, in := range ins {
		inIDs[i] = in.ID
	}
	byInbound, err := s.inboundUsers(inIDs)
	if err != nil {
		serverError(c, err)
		return
	}
	// Owner rows for everyone granted on any openvpn inbound.
	users := map[string]store.User{}
	{
		seen := map[string]bool{}
		var ids []string
		for _, us := range byInbound {
			for _, u := range us {
				if !seen[u.ID] {
					seen[u.ID] = true
					ids = append(ids, u.ID)
				}
			}
		}
		if len(ids) > 0 {
			var us []store.User
			if err := s.st.DB.Where("id IN ?", ids).Find(&us).Error; err != nil {
				serverError(c, err)
				return
			}
			for _, u := range us {
				users[u.ID] = u
			}
		}
	}
	nodeNames := map[string]string{}
	{
		var ns []store.Node
		s.st.DB.Select("id", "name").Find(&ns)
		for _, n := range ns {
			nodeNames[n.ID] = n.Name
		}
	}
	ids := make([]string, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	snap := s.shared.onlineIPs(ids)
	now := time.Now()
	for i := range ins {
		in := &ins[i]
		m := s.toModelInbound(in)
		var pools []netip.Prefix
		for _, cidr := range []string{m.Protocol.VPNPoolV4, m.Protocol.VPNPoolV6} {
			if cidr == "" {
				continue
			}
			if p, err := netip.ParsePrefix(cidr); err == nil {
				pools = append(pools, p.Masked())
			}
		}
		if len(pools) == 0 {
			continue
		}
		for _, gu := range byInbound[in.ID] {
			u, ok := users[gu.ID]
			if !ok {
				continue
			}
			for raw, at := range snap[u.ID][in.NodeID] {
				if now.Sub(at) >= onlineIPWindow {
					continue
				}
				ip := normalizeOnlineIP(raw)
				if ip == "" {
					continue
				}
				addr, err := netip.ParseAddr(ip)
				if err != nil {
					continue
				}
				inPool := false
				for _, p := range pools {
					if p.Contains(addr) {
						inPool = true
						break
					}
				}
				if !inPool {
					continue
				}
				out = append(out, gin.H{
					"userId": u.ID, "username": u.Username, "email": u.Email,
					"vpnUsername": u.VPNUsername,
					"inboundId":   in.ID, "inboundTag": in.Tag,
					"nodeId": in.NodeID, "nodeName": nodeNames[in.NodeID],
					"virtualIp": ip, "lastSeen": at,
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i]["inboundTag"].(string), out[j]["inboundTag"].(string); a != b {
			return a < b
		}
		if a, b := out[i]["username"].(string), out[j]["username"].(string); a != b {
			return a < b
		}
		return out[i]["virtualIp"].(string) < out[j]["virtualIp"].(string)
	})
	c.JSON(http.StatusOK, out)
}

// listOVPNCertsHandler returns every issued OpenVPN client
// certificate joined with its owner, plus how many openvpn inbounds
// the owner is currently authorised for (the same grant resolution
// the spec builder uses, via inboundUsers).
func (s *Server) listOVPNCertsHandler(c *gin.Context) {
	var certs []store.UserOVPNCert
	if err := s.st.DB.Order("issued_at DESC").Find(&certs).Error; err != nil {
		serverError(c, err)
		return
	}
	users := map[string]store.User{}
	if len(certs) > 0 {
		ids := make([]string, 0, len(certs))
		seen := map[string]bool{}
		for _, r := range certs {
			if !seen[r.UserID] {
				seen[r.UserID] = true
				ids = append(ids, r.UserID)
			}
		}
		var us []store.User
		if err := s.st.DB.Where("id IN ?", ids).Find(&us).Error; err != nil {
			serverError(c, err)
			return
		}
		for _, u := range us {
			users[u.ID] = u
		}
	}
	// Inbound reach per user: resolve grants once for all openvpn
	// inbounds. Shadow (share) identities carry composite ids and
	// never match a real user id, so exact matching is correct.
	reach := map[string]int{}
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreOpenVPN).Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	if len(ins) > 0 {
		inIDs := make([]string, len(ins))
		for i, in := range ins {
			inIDs[i] = in.ID
		}
		byInbound, err := s.inboundUsers(inIDs)
		if err != nil {
			serverError(c, err)
			return
		}
		for _, us := range byInbound {
			for _, u := range us {
				if _, ok := users[u.ID]; ok {
					reach[u.ID]++
				}
			}
		}
	}
	now := time.Now()
	out := make([]gin.H, 0, len(certs))
	for i := range certs {
		r := &certs[i]
		u := users[r.UserID]
		nb, na := certTimes(r)
		out = append(out, gin.H{
			"userId": r.UserID, "username": u.Username, "email": u.Email,
			"vpnUsername": u.VPNUsername,
			"serial":      r.Serial, "status": ovpnCertStatus(r, now),
			"notBefore": nb, "notAfter": na,
			"issuedAt": r.IssuedAt, "expiresAt": r.ExpiresAt, "revokedAt": r.RevokedAt,
			"deviceId": r.DeviceID, "deviceName": r.DeviceName,
			"inboundCount": reach[r.UserID],
		})
	}
	c.JSON(http.StatusOK, out)
}
