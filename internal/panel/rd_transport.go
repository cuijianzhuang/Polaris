package panel

import (
	"sort"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// --- Reachability (transport resolution) ---------------------------

type rdTransport struct {
	inbound *store.Inbound
	kind    string // "wg" | "ovpn"
}

// rdDeviceKnown reports whether (user, device) is a real device
// identity of the user on any carriage: a WG key row, an OpenVPN
// certificate, or an RD declaration. Initiation targets that fail
// this are indistinguishable from nonexistent ones (host_not_found,
// no enumeration clues — the C0 posture).
func (s *Server) rdDeviceKnown(userID, deviceID string) (bool, error) {
	if row, err := s.wgKeyRow(userID, deviceID); err != nil {
		return false, err
	} else if row != nil {
		return true, nil
	}
	if dev, err := s.rdDeviceRow(userID, deviceID); err != nil {
		return false, err
	} else if dev != nil {
		return true, nil
	}
	certs, err := s.activeOVPNCerts(userID)
	if err != nil {
		return false, err
	}
	for _, ct := range certs {
		if ct.DeviceID == deviceID {
			return true, nil
		}
	}
	return false, nil
}

// rdWGTransport finds a WireGuard inbound carrying a session from
// the controller to the host device, or nil. The scope is the C0
// distribution scope — both users entitled, client-to-client on —
// narrowed by the batch-3 group matrix when the inbound grades it,
// because the design's reachability is what the data plane would
// actually let through (§10 step 3). The host device must hold a
// live WG key; the controller's is proven by its device token.
func (s *Server) rdWGTransport(cUser, hUser *store.User, hostDeviceID, onlyInbound string) (*store.Inbound, error) {
	hostKey, err := s.wgKeyRow(hUser.ID, hostDeviceID)
	if err != nil {
		return nil, err
	}
	if hostKey == nil || hostKey.RevokedAt != nil {
		return nil, nil
	}
	var ins []store.Inbound
	q := s.st.DB.Where("enabled = ? AND core = ?", true, model.CoreWireGuard)
	if onlyInbound != "" {
		q = q.Where("id = ?", onlyInbound)
	}
	if err := q.Order("port").Find(&ins).Error; err != nil {
		return nil, err
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	byInbound, err := s.inboundUsers(ids)
	if err != nil {
		return nil, err
	}
	entitled := func(inID, uid string) bool {
		for _, x := range byInbound[inID] {
			if x.ID == uid {
				return true
			}
		}
		return false
	}
	for i := range ins {
		in := &ins[i]
		if !entitled(in.ID, cUser.ID) || !entitled(in.ID, hUser.ID) {
			continue
		}
		m := s.toModelInbound(in)
		if !m.Protocol.WGClientToClient {
			continue
		}
		if m.Protocol.WGGroupsActive() && !m.Protocol.WGGroupPairReachable(cUser.ID, hUser.ID) {
			continue
		}
		return in, nil
	}
	return nil, nil
}

// rdPanelGroupNames returns the names of the panel user groups the
// user belongs to — the OpenVPN inter-client grading key (the same
// join spec building feeds the node adapters).
func (s *Server) rdPanelGroupNames(userID string) ([]string, error) {
	var rows []struct {
		Name string
	}
	err := s.st.DB.Table("user_groups").
		Select(`"groups".name AS name`).
		Joins(`JOIN "groups" ON "groups".id = user_groups.group_id`).
		Where("user_groups.user_id = ?", userID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r.Name)
	}
	sort.Strings(names)
	return names, nil
}

// rdOVPNTransport finds an OpenVPN inbound carrying the session,
// or nil: both devices must hold live certificates (the device
// identity on this carriage), the inbound's inter-client grade
// must not be off, and — when the grade is "group" or directional
// group rules exist — the two users must share a panel group or be
// joined by a rule in either direction (a session is bidirectional
// by nature; the node's per-direction FORWARD rules plus
// connection tracking carry the media once authorised here).
func (s *Server) rdOVPNTransport(cUser *store.User, cDeviceID string, hUser *store.User, hostDeviceID, onlyInbound string) (*store.Inbound, error) {
	hasCert := func(uid, dev string) (bool, error) {
		certs, err := s.activeOVPNCerts(uid)
		if err != nil {
			return false, err
		}
		for _, ct := range certs {
			if ct.DeviceID == dev {
				return true, nil
			}
		}
		return false, nil
	}
	for _, pair := range [][2]string{{cUser.ID, cDeviceID}, {hUser.ID, hostDeviceID}} {
		ok, err := hasCert(pair[0], pair[1])
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
	}
	var ins []store.Inbound
	q := s.st.DB.Where("enabled = ? AND core = ?", true, model.CoreOpenVPN)
	if onlyInbound != "" {
		q = q.Where("id = ?", onlyInbound)
	}
	if err := q.Order("port").Find(&ins).Error; err != nil {
		return nil, err
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	byInbound, err := s.inboundUsers(ids)
	if err != nil {
		return nil, err
	}
	entitled := func(inID, uid string) bool {
		for _, x := range byInbound[inID] {
			if x.ID == uid {
				return true
			}
		}
		return false
	}
	var cGroups, hGroups []string
	groupsLoaded := false
	for i := range ins {
		in := &ins[i]
		if !entitled(in.ID, cUser.ID) || !entitled(in.ID, hUser.ID) {
			continue
		}
		m := s.toModelInbound(in)
		grade := m.Protocol.EffectiveOVPNInterClient()
		if grade == model.OVPNInterOff {
			continue
		}
		if grade == model.OVPNInterAll && len(m.Protocol.OVPNGroupRules) == 0 {
			return in, nil
		}
		if !groupsLoaded {
			if cGroups, err = s.rdPanelGroupNames(cUser.ID); err != nil {
				return nil, err
			}
			if hGroups, err = s.rdPanelGroupNames(hUser.ID); err != nil {
				return nil, err
			}
			groupsLoaded = true
		}
		shared := false
		for _, g := range cGroups {
			if containsStr(hGroups, g) {
				shared = true
				break
			}
		}
		if shared {
			return in, nil
		}
		joined := false
		for _, r := range m.Protocol.OVPNGroupRules {
			if (containsStr(cGroups, r.From) && containsStr(hGroups, r.To)) ||
				(containsStr(hGroups, r.From) && containsStr(cGroups, r.To)) {
				joined = true
				break
			}
		}
		if joined {
			return in, nil
		}
	}
	return nil, nil
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// rdResolveTransport picks the session's carriage (design §6: the
// identity is bound, not the tunnel — WireGuard first for its
// direct-connection upside, OpenVPN as the relay-only fallback). A
// named inbound pins the carriage to it.
func (s *Server) rdResolveTransport(cUser *store.User, cDeviceID string, hUser *store.User, hostDeviceID, onlyInbound string) (*rdTransport, error) {
	if onlyInbound != "" {
		var row store.Inbound
		if err := s.st.DB.First(&row, "id = ?", onlyInbound).Error; err != nil {
			return nil, nil
		}
		switch row.Core {
		case model.CoreWireGuard:
			in, err := s.rdWGTransport(cUser, hUser, hostDeviceID, onlyInbound)
			if in == nil || err != nil {
				return nil, err
			}
			return &rdTransport{inbound: in, kind: "wg"}, nil
		case model.CoreOpenVPN:
			in, err := s.rdOVPNTransport(cUser, cDeviceID, hUser, hostDeviceID, onlyInbound)
			if in == nil || err != nil {
				return nil, err
			}
			return &rdTransport{inbound: in, kind: "ovpn"}, nil
		}
		return nil, nil
	}
	if in, err := s.rdWGTransport(cUser, hUser, hostDeviceID, ""); err != nil {
		return nil, err
	} else if in != nil {
		return &rdTransport{inbound: in, kind: "wg"}, nil
	}
	if in, err := s.rdOVPNTransport(cUser, cDeviceID, hUser, hostDeviceID, ""); err != nil {
		return nil, err
	} else if in != nil {
		return &rdTransport{inbound: in, kind: "ovpn"}, nil
	}
	return nil, nil
}
