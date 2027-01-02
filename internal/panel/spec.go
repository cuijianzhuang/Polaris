package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// The panel keeps only the desired state of every node ("what it should look
// like"); agents converge onto it. Every write marks affected nodes dirty, the
// reconciler debounces and publishes a new revision when the spec changed.

// MarkDirty schedules spec rebuilds for nodes.
func (s *Server) MarkDirty(reason string, nodeIDs ...string) {
	s.dirtyMu.Lock()
	for _, id := range nodeIDs {
		if id != "" {
			s.dirty[id] = reason
		}
	}
	s.dirtyMu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// MarkAllDirty rebuilds every node (e.g. after a user or group change whose
// reach is expensive to compute precisely).
func (s *Server) MarkAllDirty(reason string) {
	var ids []string
	s.st.DB.Model(&store.Node{}).Pluck("id", &ids)
	s.MarkDirty(reason, ids...)
}

func (s *Server) runReconciler(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		}
		time.Sleep(400 * time.Millisecond) // debounce bursts of writes
		s.dirtyMu.Lock()
		batch := s.dirty
		s.dirty = map[string]string{}
		s.dirtyMu.Unlock()
		for id, reason := range batch {
			if _, _, err := s.Publish(id, reason, false); err != nil {
				s.log.Error("publish spec", "node", id, "err", err)
			}
		}
	}
}

// Publish builds the node's spec and stores a new revision if it changed (or
// force is set), then notifies the agent.
func (s *Server) Publish(nodeID, reason string, force bool) (int64, bool, error) {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	spec, blocks, err := s.buildSpec(nodeID)
	if err != nil {
		return 0, false, err
	}
	if blocks != nil {
		// Persist why each VPN inbound was held back ("" once it is
		// dispatched again) so the admin can see it in the panel.
		// Done before the unchanged-spec early return below: the
		// reason can change while the spec does not (one gate fixed,
		// another still closed).
		s.recordDispatchBlocks(nodeID, blocks)
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", nodeID).Error; err != nil {
		return 0, false, err
	}
	for attempt := 0; ; attempt++ {
		if !force && node.DesiredRev > 0 {
			if prev, err := s.loadRevision(nodeID, node.DesiredRev); err == nil && sameSpec(prev, spec) {
				return node.DesiredRev, false, nil
			}
		}
		rev, changed, err := s.storeRevision(&node, spec, reason)
		if !errors.Is(err, errRevisionRace) && !store.IsDuplicate(err) || attempt == 20 {
			return rev, changed, err
		}
		time.Sleep(time.Duration(rand.IntN(20)+1) * time.Millisecond) // let the other instance finish
		// Another instance stored a revision first: compare against it.
		if err := s.st.DB.First(&node, "id = ?", nodeID).Error; err != nil {
			return 0, false, err
		}
	}
}

// errRevisionRace means another instance moved the node's revision first.
var errRevisionRace = errors.New("node revision changed concurrently")

func (s *Server) storeRevision(node *store.Node, spec *model.NodeSpec, reason string) (int64, bool, error) {
	rev := node.DesiredRev + 1
	spec.Rev = rev
	spec.CreatedAt = time.Now().UTC()
	b, err := json.Marshal(spec)
	if err != nil {
		return 0, false, err
	}
	err = s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&store.ConfigRevision{NodeID: node.ID, Rev: rev, Spec: s.st.Box.Seal(string(b)),
			Reason: truncate(reason, 250), Status: "pending"}).Error; err != nil {
			return err
		}
		upd := map[string]any{"desired_rev": rev}
		if node.Status == "online" {
			upd["status"] = "syncing"
		}
		// Conditional: another panel instance publishing the same node at
		// the same moment makes this one retry with the next number.
		r := tx.Model(&store.Node{}).Where("id = ? AND desired_rev = ?", node.ID, node.DesiredRev).Updates(upd)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return errRevisionRace
		}
		// Keep the most recent 50 revisions.
		return tx.Where("node_id = ? AND rev <= ?", node.ID, rev-50).Delete(&store.ConfigRevision{}).Error
	})
	if err != nil {
		return 0, false, err
	}
	s.hub.NotifySpec(node.ID, rev)
	s.log.Info("spec published", "node", node.Name, "rev", rev, "reason", reason)
	return rev, true, nil
}

// loadRevision returns a stored spec.
func (s *Server) loadRevision(nodeID string, rev int64) (*model.NodeSpec, error) {
	var r store.ConfigRevision
	if err := s.st.DB.Where("node_id = ? AND rev = ?", nodeID, rev).First(&r).Error; err != nil {
		return nil, err
	}
	raw, err := s.st.Box.Open(r.Spec)
	if err != nil {
		return nil, err
	}
	var spec model.NodeSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		return nil, err
	}
	return &spec, nil
}

func sameSpec(a, b *model.NodeSpec) bool {
	x, y := a.Clone(), b.Clone()
	x.Rev, y.Rev = 0, 0
	x.CreatedAt, y.CreatedAt = time.Time{}, time.Time{}
	bx, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return bytes.Equal(bx, by)
}

// BuildSpec assembles the complete desired state of a node from the database.
func (s *Server) BuildSpec(nodeID string) (*model.NodeSpec, error) {
	spec, _, err := s.buildSpec(nodeID)
	return spec, err
}

// buildSpec is BuildSpec plus the VPN dispatch blocks it computed on
// the way: inbound id -> block code (see vpnDispatchBlock) for every
// VPN inbound it refused to dispatch. The map is nil when the gates
// were never evaluated (an unapproved user node short-circuits with
// an empty spec), non-nil otherwise.
func (s *Server) buildSpec(nodeID string) (*model.NodeSpec, map[string]string, error) {
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", nodeID).Error; err != nil {
		return nil, nil, err
	}
	spec := &model.NodeSpec{NodeID: node.ID, DefaultCore: node.DefaultCore, Inbounds: []model.Inbound{}, AutoFirewall: !node.NoFirewall,
		XrayAccessLog: node.XrayAccessLog, Geodata: s.geodataSpec(), DNS: s.dnsSpecWithUnlock(nodeID)}

	cores, err := s.nodeCores(node.ID)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range cores {
		spec.Cores = append(spec.Cores, model.CoreSpec{Type: c.Type, Version: c.Version, PrevVersion: c.PrevVersion})
	}

	if node.OwnerID != "" && node.ReviewState != "approved" {
		// A user-owned node that has not passed review (pending / rejected)
		// gets an empty configuration: the agent stays connected so the
		// admin can inspect the machine, and its core may install, but no
		// inbounds, users or anything else flows to it (design user-nodes
		// §6/§8). Admin nodes (OwnerID "") and pre-existing rows
		// (ReviewState "") never take this branch in practice — user nodes
		// always carry a review state from creation.
		return spec, nil, nil
	}

	var ins []store.Inbound
	if err := s.st.DB.Where("node_id = ?", node.ID).Order("port, tag").Find(&ins).Error; err != nil {
		return nil, nil, err
	}
	inIDs := make([]string, 0, len(ins))
	for _, i := range ins {
		inIDs = append(inIDs, i.ID)
	}
	capped, packIDs := s.nodeQuotaUsers(node.ID)
	users, err := s.inboundUsers(inIDs, packIDs...)
	if err != nil {
		return nil, nil, err
	}
	// Game acceleration (design game-acceleration D3): the game
	// inbound's user set is assembled separately — shadow identities
	// of entitled users, never the grant-based list (and never share
	// shadows). At most one inbound per node is substituted.
	gameUsers, err := s.gameSpecUsers(&node, ins)
	if err != nil {
		return nil, nil, err
	}
	certCache := map[string]*store.Certificate{}
	var tunnelInbounds []string
	if err := s.st.DB.Table("endpoints").Joins("JOIN cdn_profiles ON cdn_profiles.id = endpoints.cdn_profile_id JOIN inbounds ON inbounds.id = endpoints.inbound_id").Where("inbounds.node_id = ? AND cdn_profiles.origin_mode = ?", node.ID, "tunnel").Distinct().Pluck("endpoints.inbound_id", &tunnelInbounds).Error; err != nil {
		return nil, nil, err
	}
	spec.IPLimits = map[string]int{}
	limited := map[string]store.User{} // candidates for per-user speed limits
	l4Landings, err := s.l4ProxyLandings()
	if err != nil {
		return nil, nil, err
	}
	// Live OpenVPN device certificates grouped by user (design
	// openvpn-devices batch 1): a user with N devices expands to N
	// spec entries, one per certificate CN, all with the user's ID
	// so daemon bytecount still books to the user.
	ovpnByUser := map[string][]ovpnCNRef{}
	// User -> panel user-group names, for the OpenVPN inter-client
	// grading / group rules the adapter enforces on the node.
	ovpnGroups := map[string][]string{}
	if hasOpenVPNInbound(ins) {
		var ug []struct {
			UserID string
			Name   string
		}
		if err := s.st.DB.Table("user_groups").
			Select(`user_groups.user_id AS user_id, "groups".name AS name`).
			Joins(`JOIN "groups" ON "groups".id = user_groups.group_id`).
			Scan(&ug).Error; err == nil {
			for _, r := range ug {
				ovpnGroups[r.UserID] = append(ovpnGroups[r.UserID], r.Name)
			}
			for _, names := range ovpnGroups {
				sort.Strings(names)
			}
		}
	}
	// netKey joins a (user, device) pair for the per-device
	// network-config maps below (OpenVPN and WireGuard alike).
	netKey := func(userID, deviceID string) string { return userID + "\x00" + deviceID }
	// Live WireGuard device keys grouped by user (design
	// wireguard-mesh batch 0): a user with N devices expands to N
	// spec entries, one per peer public key, all with the user's ID
	// so traffic still books to the user.
	wgByUser := map[string][]store.UserWGKey{}
	// Per-device WireGuard network config (pinned address +
	// announced subnets), keyed inbound -> (user, device) with the
	// same key shape as ovpnNet.
	wgNet := map[string]map[string]store.WGStaticIP{}
	if hasWireGuardInbound(ins) {
		if m, err := s.activeWGKeysByUser(); err == nil {
			wgByUser = m
		}
		var rows []store.WGStaticIP
		if err := s.st.DB.Find(&rows).Error; err == nil {
			for _, r := range rows {
				byDevice := wgNet[r.InboundID]
				if byDevice == nil {
					byDevice = map[string]store.WGStaticIP{}
					wgNet[r.InboundID] = byDevice
				}
				byDevice[netKey(r.UserID, r.DeviceID)] = r
			}
		}
	}
	// Per-device OpenVPN client network config (static IP +
	// announced subnets + push options), keyed inbound -> (user,
	// device).
	ovpnNet := map[string]map[string]store.OVPNStaticIP{}
	ovpnNetKey := netKey
	if hasOpenVPNInbound(ins) {
		if m, err := s.activeOVPNCNs(); err == nil {
			ovpnByUser = activeOVPNCertsByUser(m)
		}
		var rows []store.OVPNStaticIP
		if err := s.st.DB.Find(&rows).Error; err == nil {
			for _, r := range rows {
				byDevice := ovpnNet[r.InboundID]
				if byDevice == nil {
					byDevice = map[string]store.OVPNStaticIP{}
					ovpnNet[r.InboundID] = byDevice
				}
				byDevice[ovpnNetKey(r.UserID, r.DeviceID)] = r
			}
		}
	}
	// blocks collects the VPN dispatch verdicts of this build
	// (inbound id -> block code, see vpnDispatchBlock); Publish
	// persists them so a held-back inbound explains itself in the UI.
	blocks := map[string]string{}
	for i := range ins {
		m := s.toModelInbound(&ins[i])
		if ins[i].RelayAccess.V.Enabled && ins[i].RelayAccess.V.ProxyProtocol > 0 {
			m.Transport.AcceptProxyProtocol = true
		} else if l4Landings[ins[i].ID] && s.autoProxyCompatible(&ins[i]) {
			// L4 passthrough chain landing: the relay forwarder sends a
			// PROXY header, so the landing core must expect one even when
			// the operator never opened relay access. Without this the
			// chain only ever reports the relay's own address.
			m.Transport.AcceptProxyProtocol = true
		}
		// Forwarding trust is derived only when buildFronts moves this
		// listener behind the managed, sanitizing loopback proxy.
		m.Transport.TrustedForwardedFor = nil
		switch m.Transport.Type {
		case model.TransWS, model.TransHTTPUpgrade, model.TransXHTTP, model.TransGRPC:
			// An explicit impossible header also disables Xray's permissive
			// fallback on agents that already support trustedForwardedFor.
			m.Transport.TrustedForwardedFor = []string{""}
		}
		if m.Security.Type == model.SecTLS && m.Security.CertificateID != "" {
			c, ok := certCache[m.Security.CertificateID]
			if !ok {
				c = &store.Certificate{}
				if err := s.st.DB.First(c, "id = ?", m.Security.CertificateID).Error; err != nil {
					c = nil
				}
				certCache[m.Security.CertificateID] = c
			}
			if c != nil {
				m.Security.CertPEM = c.Cert
				m.Security.KeyPEM = s.st.Box.MustOpen(c.Key)
			}
		}
		if m.Core == model.CoreStrongswan || m.Core == model.CoreOpenVPN || m.Core == model.CoreWireGuard {
			// VPN inbounds (design vpn-protocols D2/D4, openvpn-module,
			// wireguard-mesh §8) fail closed: never dispatched to a node
			// whose agent does not advertise the per-protocol capability,
			// and an inbound missing its key material (certificate for
			// IKEv2, PSK for L2TP/XAUTH, tls-crypt server key for
			// OpenVPN, server keypair for WireGuard) is dropped rather
			// than rendered broken on the node. The block code is
			// recorded so the drop is visible in the panel, not
			// silent (see vpnDispatchBlock).
			if code := vpnDispatchBlock(node.AgentFeatures.V, &m); code != "" {
				blocks[m.ID] = code
				continue
			}
		}
		if m.Core == model.CoreOpenVPN {
			// CA / server cert / CRL material is resolved here from
			// the panel PKI; any failure drops the inbound rather
			// than rendering a broken daemon.
			ca, caRow, err := s.ovpnCA()
			if err != nil {
				return nil, nil, err
			}
			certPEM, keyPEM, err := s.ovpnServerCert(ca, &ins[i], &node)
			if err != nil {
				return nil, nil, err
			}
			crlPEM, err := s.ovpnCRLCombined()
			if err != nil {
				return nil, nil, err
			}
			_ = caRow
			m.Security.CACertPEM = s.ovpnTrustBundlePEM()
			m.Security.CertPEM, m.Security.KeyPEM, m.Security.CRLPEM = certPEM, keyPEM, crlPEM
		}
		if slices.Contains(tunnelInbounds, m.ID) {
			if tunnel, err := s.inboundTunnel(&m, m.ID); err != nil {
				return nil, nil, err
			} else if tunnel {
				// cloudflared runs on this host and the origin is loopback-only.
				// Cloudflare overwrites this visitor header at its edge.
				m.Transport.TrustedForwardedFor = []string{"CF-Connecting-IP"}
			}
		}
		inUsers := users[m.ID]
		if gs, isGame := gameUsers[m.ID]; isGame {
			inUsers = gs // game inbound: shadow identities only (D3)
		}
		// Device expansion (OpenVPN and WireGuard): each served user
		// yields one entry per live device credential; every other
		// core yields the single plain entry it always did.
		type specEntry struct {
			u        store.User
			cn       string // device certificate CN (OpenVPN only)
			deviceID string
			wgKey    *store.UserWGKey // device key (WireGuard only)
		}
		var entries []specEntry
		for _, u := range inUsers {
			if m.Core == model.CoreOpenVPN {
				if strings.Contains(u.ID, "#") {
					continue // share shadows never hold certificates
				}
				for _, ref := range ovpnByUser[u.ID] {
					entries = append(entries, specEntry{u: u, cn: certCN(ref.Cert.CertPEM), deviceID: ref.Cert.DeviceID})
				}
				continue
			}
			if m.Core == model.CoreWireGuard {
				if strings.Contains(u.ID, "#") {
					continue // share shadows never hold device keys
				}
				for i := range wgByUser[u.ID] {
					key := wgByUser[u.ID][i]
					entries = append(entries, specEntry{u: u, deviceID: key.DeviceID, wgKey: &key})
				}
				continue
			}
			entries = append(entries, specEntry{u: u})
		}
		for _, e := range entries {
			u := e.u
			if capped[u.ID] {
				continue // per-node cap reached
			}
			mu := u.ToModel()
			if m.Core == model.CoreOpenVPN {
				// Only devices holding a live OpenVPN certificate
				// are served; the adapter maps entries by CN.
				if e.cn == "" {
					continue // unknown identity: fail closed (§10)
				}
				mu.VPNUsername = e.cn
				mu.OVPNGroups = ovpnGroups[u.ID]
				if m.Protocol.OVPNStaticIP {
					ip, err := s.ovpnStaticIPFor(u.ID, e.deviceID, m.ID, m.Protocol.VPNPoolV4)
					if err != nil {
						return nil, nil, err
					}
					mu.VPNStaticIP = ip
				}
				if row, ok := ovpnNet[m.ID][ovpnNetKey(u.ID, e.deviceID)]; ok {
					mu.OVPNSubnets, mu.OVPNPushRoutes, mu.OVPNPushDNS = ovpnNetLists(row)
				}
				// Per-user auth mode override (ovpn-auth-batch2):
				// the effective mode decides what this user needs
				// on this inbound. A certpass-effective user needs
				// the VPN password for the daemon's verify helper;
				// a cert holder without one cannot authenticate —
				// they stay in the served set with an empty
				// password and the adapter renders no credentials
				// row for them, so the helper refuses the login
				// (documented: a certpass override requires a VPN
				// password to be set). A certonly-effective user is
				// served with or without a password. The password
				// stays user-level across devices (design D5).
				mu.OVPNModeOverride = u.OVPNModeOverride
				if effMode, effTOTP := m.Protocol.EffectiveOVPNMode(u.OVPNModeOverride); effMode == model.OVPNModeCertPass {
					if u.VPNPasswordEnc != "" {
						mu.VPNPassword = s.st.Box.MustOpen(u.VPNPasswordEnc)
					}
					// TOTP second factor (ovpn-totp): the seed
					// rides along only when TOTP applies to this
					// user on this inbound and the user finished
					// binding. An unbound user stays in the set
					// with an empty seed, which the adapter renders
					// as an explicit unbound marker so the verify
					// helper refuses the login instead of the user
					// silently vanishing from the node.
					if effTOTP && u.VPNTOTPEnabled && u.VPNTOTPSecretEnc != "" {
						mu.VPNTOTPSecret = s.st.Box.MustOpen(u.VPNTOTPSecretEnc)
					}
				}
			}
			if m.Core == model.CoreWireGuard {
				// Only devices holding a live WireGuard key are
				// served; the adapter maps entries by public key.
				// Every served device owns a pinned address (there
				// is no dynamic-pool mode in the mesh design), and
				// its announced subnets ride along for the peer's
				// AllowedIPs.
				if e.wgKey == nil || e.wgKey.PubKey == "" {
					continue // unknown identity: fail closed
				}
				ip, err := s.wgStaticIPFor(u.ID, e.deviceID, m.ID, m.Protocol.VPNPoolV4)
				if err != nil {
					return nil, nil, err
				}
				mu.VPNStaticIP = ip
				mu.WGPubKey = e.wgKey.PubKey
				if e.wgKey.PskEnc != "" {
					mu.WGPresharedKey = s.st.Box.MustOpen(e.wgKey.PskEnc)
				}
				if row, ok := wgNet[m.ID][netKey(u.ID, e.deviceID)]; ok {
					mu.WGSubnets = wgSubnetList(row)
				}
				// Graded inter-client groups (batch 3): the
				// adapter's FORWARD policy keys on the group the
				// panel resolved for this user; ungrouped users
				// carry "" and form singleton groups node-side.
				if m.Protocol.WGGroupsActive() {
					mu.WGGroup = m.Protocol.WGGroupOf(u.ID)
				}
			}
			if m.Core == model.CoreStrongswan {
				// VPN inbounds serve only main identities holding a
				// complete VPN credential pair (design D3); share
				// shadows and unprovisioned users never reach the
				// node's secrets.
				if strings.Contains(u.ID, "#") || u.VPNUsername == "" || u.VPNPasswordEnc == "" {
					continue
				}
				mu.VPNUsername = u.VPNUsername
				mu.VPNPassword = s.st.Box.MustOpen(u.VPNPasswordEnc)
			}
			m.Users = append(m.Users, mu)
			if u.IPLimit > 0 {
				spec.IPLimits[u.ID] = u.IPLimit
			}
		}
		sort.Slice(m.Users, func(a, b int) bool {
			if m.Users[a].ID != m.Users[b].ID {
				return m.Users[a].ID < m.Users[b].ID
			}
			// One user expands to one entry per VPN device: order
			// those by CN for OpenVPN (the default device's bare
			// username sorts before its "~"-suffixed siblings) and
			// by peer public key for WireGuard.
			if m.Users[a].VPNUsername != m.Users[b].VPNUsername {
				return m.Users[a].VPNUsername < m.Users[b].VPNUsername
			}
			return m.Users[a].WGPubKey < m.Users[b].WGPubKey
		})
		if m.Core == model.CoreOpenVPN && m.Protocol.OVPNDMZUser != "" {
			// Resolve the DMZ client to its pinned tunnel address:
			// the entry whose CN is the bare VPN username is the
			// user's default device, and static allocation above
			// already filled its address. A DMZ user not served on
			// this inbound (or without an address) leaves OVPNDMZIP
			// empty and the adapter renders no DMZ rules at all —
			// fail closed, never a guessed target.
			for _, mu := range m.Users {
				if mu.VPNUsername == m.Protocol.OVPNDMZUser && mu.VPNStaticIP != "" {
					m.Protocol.OVPNDMZIP = mu.VPNStaticIP
					break
				}
			}
		}
		if m.Core != model.CoreHysteria && m.Core != model.CoreStrongswan && m.Core != model.CoreOpenVPN && m.Core != model.CoreWireGuard { // Hysteria2 / VPN cores cannot route by user
			for _, u := range users[m.ID] {
				if !capped[u.ID] {
					limited[u.ID] = u
				}
			}
		}
		if ins[i].SpeedLimitMbps > 0 && m.Enabled && m.Port > 0 && !strings.HasPrefix(m.Listen, "127.") {
			spec.SpeedLimits = append(spec.SpeedLimits, model.SpeedLimit{Tag: m.Tag, Port: m.Port, Network: m.Network(), Mbps: ins[i].SpeedLimitMbps})
		}
		spec.Inbounds = append(spec.Inbounds, m)
	}
	resolveFallbacks(spec.Inbounds)
	if spec.AccessRules, err = s.buildAccessRules(node.ID); err != nil {
		return nil, nil, err
	}
	spec.UserLimits = s.userLimits(limited)

	if spec.Outbounds, err = s.buildOutbounds(node.ID); err != nil {
		return nil, nil, err
	}
	if spec.Routes, err = s.buildRoutes(node.ID); err != nil {
		return nil, nil, err
	}
	collapseBlockedSourcePaths(spec)
	if spec.Forwards, err = s.buildForwards(node.ID); err != nil {
		return nil, nil, err
	}
	if len(spec.GostForwards()) > 0 && !spec.HasCore(model.CoreGost) {
		spec.Cores = append(spec.Cores, model.CoreSpec{Type: model.CoreGost})
	}
	if len(spec.RealmForwards()) > 0 && !spec.HasCore(model.CoreForwarder) {
		spec.Cores = append(spec.Cores, model.CoreSpec{Type: model.CoreForwarder})
	}
	spec.Fronts = s.buildFronts(spec)
	// Mux members continue the fronting loopback allocation so the two
	// port-sharing mechanisms never hand out the same internal port.
	spec.Muxes = s.buildMuxes(spec, frontInternalBase+len(spec.Fronts))
	spec.Unlock = s.buildUnlock(spec)
	s.applyUnlockProxy(spec)
	if err := s.buildWebsites(spec); err != nil {
		return nil, nil, err
	}
	if err := s.buildManagedTunnels(spec); err != nil {
		return nil, nil, err
	}
	if spec.HasWebFront() && !spec.HasCore(model.CoreCaddy) {
		spec.Cores = append(spec.Cores, model.CoreSpec{Type: model.CoreCaddy})
	}
	return spec, blocks, nil
}

// inboundUsers maps inbound id -> authorised users: active users granted via
// groups or direct node / inbound bindings, plus service accounts of outbounds/chains that target the inbound.
// packIDs are limited users still served by a node traffic pack.
func (s *Server) inboundUsers(inboundIDs []string, packIDs ...string) (map[string][]store.User, error) {
	out := map[string][]store.User{}
	if len(inboundIDs) == 0 {
		return out, nil
	}
	type row struct {
		InboundID string
		store.User
	}
	var rows []row
	now := time.Now().UTC()
	err := s.st.DB.Table("users").
		Select("DISTINCT grants.inbound_id AS inbound_id, users.*").
		Joins("JOIN ("+store.GrantsSQL+") grants ON grants.user_id = users.id").
		Where("grants.inbound_id IN ? AND (users.status = ? OR (users.status = ? AND users.id IN ?)) AND users.is_service = ? AND (users.banned_until IS NULL OR users.banned_until < ?)",
			inboundIDs, "active", "limited", append(packIDs, ""), false, now).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.InboundID] = append(out[r.InboundID], r.User)
	}
	// Service accounts used by node_ref outbounds pointing at these inbounds.
	var refs []store.Outbound
	if err := s.st.DB.Where("node_ref_inbound_id IN ? AND service_user_id <> ''", inboundIDs).Find(&refs).Error; err != nil {
		return nil, err
	}
	for _, o := range refs {
		var u store.User
		if err := s.st.DB.First(&u, "id = ?", o.ServiceUserID).Error; err == nil {
			out[o.NodeRefInboundID] = appendUnique(out[o.NodeRefInboundID], u)
		}
	}
	// Share subscriptions (design share-subscriptions §5): every served
	// main user also appears once per served share, under the composite
	// identity "<user>#<share>" and with the share's own credentials, so
	// cores distinguish the share's connections (and SS2022 derives a
	// per-share password from its seed). A share is only pushed while its
	// main user is in this inbound's served set — a stopped main account
	// takes all its shares down with it (D5). The dedicated-Snell filter
	// below keys on exact user ids, so share identities never match it.
	{
		seen := map[string]bool{}
		var mainIDs []string
		for _, us := range out {
			for _, u := range us {
				if !seen[u.ID] {
					seen[u.ID] = true
					mainIDs = append(mainIDs, u.ID)
				}
			}
		}
		byUser, err := s.servedShares(mainIDs, now)
		if err != nil {
			return nil, err
		}
		for inID, us := range out {
			for _, u := range us {
				for _, sh := range byUser[u.ID] {
					shadow := shadowUser(&u, &sh)
					shadow.ID = shareIdentity(u.ID, sh.ID)
					out[inID] = append(out[inID], shadow)
				}
			}
		}
	}
	var dedicated []store.Inbound
	if err := s.st.DB.Where("id IN ?", inboundIDs).Find(&dedicated).Error; err != nil {
		return nil, err
	}
	for _, in := range dedicated {
		if in.Protocol.V.Type != model.ProtoSnell || in.Protocol.V.SnellAuth != "psk" {
			continue
		}
		users := out[in.ID]
		out[in.ID] = nil
		for _, u := range users {
			if u.ID == in.Protocol.V.SnellUserID {
				out[in.ID] = append(out[in.ID], u)
			}
		}
	}
	return out, nil
}

func appendUnique(us []store.User, u store.User) []store.User {
	for _, x := range us {
		if x.ID == u.ID {
			return us
		}
	}
	return append(us, u)
}

// buildOutbounds resolves node_ref outbounds into concrete client outbounds.
func (s *Server) buildOutbounds(nodeID string) ([]model.Outbound, error) {
	var obs []store.Outbound
	if err := s.st.DB.Where("node_id = ?", nodeID).Order("created_at").Find(&obs).Error; err != nil {
		return nil, err
	}
	var out []model.Outbound
	for _, o := range obs {
		m := model.Outbound{ID: o.ID, NodeID: o.NodeID, Tag: o.Tag, Type: o.Type, Settings: o.Settings, Detour: o.Detour}
		if o.Type == model.OutSourceRef {
			m = s.resolveSourceRef(o)
		}
		if o.Type == model.OutNodeRef {
			r, err := s.resolveNodeRef(&o)
			if err != nil {
				return nil, fmt.Errorf("outbound %s: %w", o.Tag, err)
			}
			m = *r
		}
		out = append(out, m)
	}
	return s.filterGroupMembers(obs, out), nil
}

// resolveNodeRef turns a reference to another node's inbound into a concrete
// outbound, filling address and service-account credentials.
func (s *Server) resolveNodeRef(o *store.Outbound) (*model.Outbound, error) {
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", o.NodeRefInboundID).Error; err != nil {
		return nil, fmt.Errorf("referenced inbound: %w", err)
	}
	var target store.Node
	if err := s.st.DB.First(&target, "id = ?", in.NodeID).Error; err != nil {
		return nil, err
	}
	var svc store.User
	if err := s.st.DB.First(&svc, "id = ?", o.ServiceUserID).Error; err != nil {
		return nil, fmt.Errorf("service account: %w", err)
	}
	m := s.toModelInbound(&in)
	if master := s.fallbackMasters([]string{in.NodeID})[in.ID]; master != nil {
		// Fallback child: reachable only through the master's port and TLS.
		mm := s.toModelInbound(master)
		m.Port, m.Security = mm.Port, mm.Security
	}
	if err := s.checkNodeRefReality(o.NodeID, &m); err != nil {
		return nil, err
	}
	if err := s.checkNodeRefTransportOn(s.st.DB, o.NodeID, &m); err != nil {
		return nil, err
	}
	set := model.OutboundSettings{Server: nodeHost(&target), Port: m.Port}
	var typ model.OutboundType
	switch m.Protocol.Type {
	case model.ProtoVLESS:
		typ, set.UUID, set.Flow, set.Encryption = model.OutVLESS, svc.UUID, m.Protocol.Flow, m.Protocol.Encryption
	case model.ProtoVMess:
		typ, set.UUID = model.OutVMess, svc.UUID
	case model.ProtoTrojan:
		typ, set.Password = model.OutTrojan, svc.Password
	case model.ProtoShadowsocks:
		typ, set.Method = model.OutShadowsocks, m.Protocol.Method
		u := svc.ToModel()
		set.Password = ssClientPassword(&m, &u)
	case model.ProtoHysteria2:
		typ, set.Password, set.ObfsPassword = model.OutHysteria2, svc.Password, m.Protocol.ObfsPassword
		if m.Protocol.Obfs == "" {
			set.ObfsPassword = ""
		}
	case model.ProtoTUIC:
		typ, set.UUID, set.Password, set.CongestionControl = model.OutTUIC, svc.UUID, svc.Password, m.Protocol.CongestionControl
	case model.ProtoSOCKS:
		typ, set.Username, set.Password = model.OutSOCKS, svc.ID, svc.Password
	case model.ProtoHTTP:
		typ, set.Username, set.Password = model.OutHTTP, svc.ID, svc.Password
	default:
		return nil, fmt.Errorf("protocol %s cannot be used as a chain hop", m.Protocol.Type)
	}
	t := m.Transport
	if t.Type != model.TransTCP && t.Type != model.TransQUIC {
		set.Transport = &t
	}
	if m.Security.Type != model.SecNone {
		ct := &model.ClientTLS{Type: m.Security.Type, ServerName: m.Security.ServerName, ALPN: m.Security.ALPN,
			Insecure: s.tlsInsecure(m.Security.CertificateID)}
		if m.Protocol.Type == model.ProtoTUIC && len(ct.ALPN) == 0 {
			// TUIC runs over QUIC/TLS; a server without ALPN h3 rejects
			// the handshake. Inbounds default it at creation, but an
			// older row may lack it.
			ct.ALPN = []string{"h3"}
		}
		if m.Security.Type == model.SecReality {
			ct.ServerName = first(m.Security.RealityServerNames)
			ct.PublicKey = m.Security.RealityPublicKey
			ct.ShortID = first(m.Security.RealityShortIDs)
			ct.Fingerprint = "chrome"
			ct.SpiderX, ct.Mldsa65Verify = m.Security.RealitySpiderX, m.Security.RealityMldsa65Verify
		}
		set.Security = ct
	}
	b, _ := json.Marshal(set)
	return &model.Outbound{ID: o.ID, NodeID: o.NodeID, Tag: o.Tag, Type: typ, Settings: b, Detour: o.Detour}, nil
}

// Client subscriptions already omit these servers for sing-box/mihomo. Apply
// the same restriction to server-to-server node_ref clients used by chains.
func (s *Server) checkNodeRefReality(sourceNode string, target *model.Inbound) error {
	if target.Core != model.CoreXray || target.Security.Type != model.SecReality {
		return nil
	}
	var server store.Core
	if err := s.st.DB.First(&server, "node_id = ? AND type = ?", target.NodeID, model.CoreXray).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	version := orDefault(server.RunningVersion, server.Version)
	if !core.VersionAtLeast(version, model.XrayPQRealityVersion) {
		return nil
	}
	var sources []store.Core
	if err := s.st.DB.Where("node_id = ? AND type IN ?", sourceNode, []model.CoreType{model.CoreSingbox, model.CoreMihomo}).Find(&sources).Error; err != nil {
		return err
	}
	if len(sources) > 0 {
		return fmt.Errorf("落地 Xray %s 的 REALITY 要求 X25519MLKEM768，%s 出站无法连接；请选择兼容的落地入站", version, sources[0].Type)
	}
	return nil
}

// buildRoutes resolves user-group conditions into user ids.
func (s *Server) buildRoutes(nodeID string) ([]model.RouteRule, error) {
	var rs []store.RoutingRule
	if err := s.st.DB.Where("node_id IN ?", []string{nodeID, model.GlobalNodeID}).Order("priority").Find(&rs).Error; err != nil {
		return nil, err
	}
	var tags []string
	s.st.DB.Model(&store.Outbound{}).Where("node_id = ?", nodeID).Pluck("tag", &tags)
	have := map[string]bool{"direct": true, "block": true}
	for _, t := range tags {
		have[t] = true
	}
	var out []model.RouteRule
	var sets map[string]*store.RuleSet
	for _, r := range rs {
		if len(r.Match.V.RuleSets) > 0 {
			sets = s.ruleSetsByTag()
			break
		}
	}
	// Inbounds bound to an egress come first.
	var ins []store.Inbound
	s.st.DB.Where("node_id = ? AND outbound_tag <> ''", nodeID).Find(&ins)
	for _, in := range ins {
		if have[in.OutboundTag] {
			out = append(out, model.RouteRule{ID: "inbound-" + in.ID, NodeID: nodeID, Priority: -1000,
				Match: model.RouteMatch{Inbound: []string{in.Tag}}, Outbound: in.OutboundTag})
		}
	}
	for _, r := range rs {
		if r.NodeID == model.GlobalNodeID && !have[r.OutboundTag] {
			continue // global rule targeting an egress this node does not have
		}
		m := r.Match.V
		if len(m.UserGroups) > 0 {
			var ids []string
			s.st.DB.Model(&store.UserGroup{}).Where("group_id IN ?", m.UserGroups).Distinct().Pluck("user_id", &ids)
			sort.Strings(ids)
			m.Users = append(m.Users, ids...)
		}
		out = append(out, expandRuleSets(model.RouteRule{ID: r.ID, NodeID: nodeID, Match: m, Outbound: r.OutboundTag, Priority: r.Priority}, sets)...)
	}
	sortRules(out)
	return out, nil
}

// buildForwards emits L4 forwards for relay hops of l4 chains on this node.
func (s *Server) buildForwards(nodeID string) ([]model.ForwardRule, error) {
	var chains []store.Chain
	if err := s.st.DB.Where("mode = ?", "l4").Find(&chains).Error; err != nil {
		return nil, err
	}
	// Batch-load the landing inbounds and next-hop nodes of participating
	// chains up front: spec rebuilds run per node on every dirty mark, so a
	// First per chain (or per hop) multiplied across nodes dominates the run.
	var participating []store.Chain
	var inboundIDs, nextNodeIDs []string
	for _, c := range chains {
		if c.Disabled {
			continue
		}
		hops := c.Hops.V
		if len(hops) < 2 {
			continue
		}
		participates := false
		for _, h := range hops {
			participates = participates || h.NodeID == nodeID
		}
		if !participates {
			continue
		}
		participating = append(participating, c)
		inboundIDs = append(inboundIDs, hops[len(hops)-1].InboundID)
		for i := 0; i < len(hops)-1; i++ {
			if hops[i].NodeID == nodeID {
				nextNodeIDs = append(nextNodeIDs, hops[i+1].NodeID)
			}
		}
	}
	var loaded []store.Inbound
	if len(inboundIDs) > 0 {
		if err := s.st.DB.Where("id IN ?", inboundIDs).Find(&loaded).Error; err != nil {
			return nil, err
		}
	}
	inbounds := make(map[string]store.Inbound, len(loaded))
	for _, in := range loaded {
		inbounds[in.ID] = in
	}
	var nodeRows []store.Node
	if len(nextNodeIDs) > 0 {
		if err := s.st.DB.Where("id IN ?", nextNodeIDs).Find(&nodeRows).Error; err != nil {
			return nil, err
		}
	}
	nodeByID := make(map[string]store.Node, len(nodeRows))
	for _, n := range nodeRows {
		nodeByID[n.ID] = n
	}
	var out []model.ForwardRule
	for _, c := range participating {
		hops := c.Hops.V
		landing := hops[len(hops)-1]
		in, ok := inbounds[landing.InboundID]
		if !ok {
			continue
		}
		if c.Managed && !in.Enabled {
			continue
		}
		if in.RelayAccess.V.Enabled {
			if _, e := checkRelayAccessChain(s.st.DB, in, &c); errors.Is(e, errRelayNodeGone) {
				continue
			} else if e != nil {
				return nil, e
			}
		}
		if c.Managed && c.TunnelType != "" {
			nodes, e := relayNodes(s.st.DB, &c)
			if errors.Is(e, errRelayNodeGone) {
				continue
			}
			if e != nil {
				return nil, e
			}
			auth, e := s.st.Box.Open(c.TunnelAuth)
			if e != nil || auth == "" {
				return nil, fmt.Errorf("managed relay %s: invalid tunnel authentication", c.ID)
			}
			out = append(out, managedRelayForwards(&c, nodes, in, auth)[nodeID]...)
			continue
		}
		mi := s.toModelInbound(&in)
		mi.Normalize()
		for i := 0; i < len(hops)-1; i++ {
			if hops[i].NodeID != nodeID {
				continue
			}
			next := hops[i+1]
			nn, ok := nodeByID[next.NodeID]
			if !ok {
				continue
			}
			port := next.Port
			if i+1 == len(hops)-1 {
				port = in.Port
			}
			sendProxy := in.RelayAccess.V.ProxyProtocol
			if sendProxy <= 0 && c.TunnelType == "" && s.autoProxyCompatible(&in) {
				// Same auto-enable as the landing inbound above: a
				// compatible L4 landing carries the client IP without
				// manual relay access. An explicitly configured version
				// wins and is never downgraded.
				sendProxy = 1
			}
			out = append(out, model.ForwardRule{
				Tag: fmt.Sprintf("chain-%s-%d", c.ID, i), Listen: hops[i].Port, Network: mi.Network(),
				Target:    net.JoinHostPort(nodeHost(&nn), strconv.Itoa(port)),
				SendProxy: sendProxy, AcceptProxy: sendProxy > 0 && i > 0,
			})
		}
	}
	return append(out, s.standaloneForwards(nodeID)...), nil
}

// nodeHost is the address other nodes and clients use to reach a node.
// nodeHost is the address clients use for a node: the configured address,
// else its domain, else the public IP the agent detected (so a node added
// without an address still yields working links).
// nodeHost is the address clients and other nodes dial: the node's domain
// when it has one (it survives IP changes), else its address, else the
// IP the agent detected.
func nodeHost(n *store.Node) string {
	for _, h := range []string{n.Domain, n.Address, n.PublicIPv4, n.PublicIPv6} {
		if h = strings.TrimSpace(h); h != "" {
			return h
		}
	}
	return ""
}

// nodeOrigin is what a DNS record pointing at the node should hold: an IP
// when one is known (a CNAME to the node's own domain could loop back to
// the record being written), else nodeHost.
func nodeOrigin(n *store.Node) string {
	if ip := net.ParseIP(strings.TrimSpace(n.Address)); ip != nil {
		return ip.String()
	}
	for _, h := range []string{n.PublicIPv4, n.PublicIPv6} {
		if h = strings.TrimSpace(h); h != "" {
			return h
		}
	}
	return nodeHost(n)
}

// nodesForInbounds returns node ids hosting the inbounds plus nodes whose
// outbounds or chains reference them (dependency fan-out).
func (s *Server) nodesForInbounds(inboundIDs ...string) []string {
	set := map[string]bool{}
	var ins []store.Inbound
	s.st.DB.Where("id IN ?", inboundIDs).Find(&ins)
	for _, i := range ins {
		set[i.NodeID] = true
	}
	var refs []string
	s.st.DB.Model(&store.Outbound{}).Where("node_ref_inbound_id IN ?", inboundIDs).Pluck("node_id", &refs)
	for _, r := range refs {
		set[r] = true
	}
	var chains []store.Chain
	s.st.DB.Find(&chains)
	for _, c := range chains {
		for _, h := range c.Hops.V {
			for _, id := range inboundIDs {
				if h.InboundID == id {
					for _, hh := range c.Hops.V {
						set[hh.NodeID] = true
					}
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}

// nodesForUsers returns nodes hosting inbounds granted to the users.
func (s *Server) nodesForUsers(userIDs ...string) []string {
	var ids []string
	s.st.DB.Table("inbounds").
		Joins("JOIN ("+store.GrantsSQL+") grants ON grants.inbound_id = inbounds.id").
		Where("grants.user_id IN ?", userIDs).Distinct().Pluck("inbounds.node_id", &ids)
	ids = append(ids, s.userForwardNodes(userIDs...)...) // their self-service forwards follow the account
	// Routing rules may reference groups the users belong to.
	var gids []string
	s.st.DB.Model(&store.UserGroup{}).Where("user_id IN ?", userIDs).Pluck("group_id", &gids)
	if len(gids) > 0 {
		var rules []store.RoutingRule
		s.st.DB.Find(&rules)
		for _, r := range rules {
			for _, g := range r.Match.V.UserGroups {
				for _, x := range gids {
					if g == x {
						ids = append(ids, r.NodeID)
					}
				}
			}
		}
	}
	return ids
}

func first(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	// Keep the byte limit without splitting a UTF-8 character. Audit strings
	// are stored as PostgreSQL text; an incomplete rune aborts the transaction.
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// groupPlans returns, per user, the highest speed plan (up, down Mbps)
// among the user's groups.
func (s *Server) groupPlans(ids []string) map[string][2]int {
	plan := map[string][2]int{}
	if len(ids) == 0 {
		return plan
	}
	type row struct {
		UserID        string
		SpeedUpMbps   int
		SpeedDownMbps int
	}
	var rows []row
	s.st.DB.Table("user_groups").Select("user_groups.user_id, groups.speed_up_mbps, groups.speed_down_mbps").
		Joins("JOIN groups ON groups.id = user_groups.group_id").
		Where("user_groups.user_id IN ? AND (groups.speed_up_mbps > 0 OR groups.speed_down_mbps > 0)", ids).Scan(&rows)
	for _, r := range rows {
		p := plan[r.UserID]
		plan[r.UserID] = [2]int{max(p[0], r.SpeedUpMbps), max(p[1], r.SpeedDownMbps)}
	}
	return plan
}

// effectiveSpeed is the user's own rate per direction, else the plan's.
func effectiveSpeed(u *store.User, plan [2]int) (up, down int) {
	up, down = u.SpeedUpMbps, u.SpeedDownMbps
	if up <= 0 {
		up = plan[0]
	}
	if down <= 0 {
		down = plan[1]
	}
	return up, down
}
