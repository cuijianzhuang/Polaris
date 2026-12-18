package panel

import (
	"net/http"
	"sort"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Rich WireGuard sessions (design wireguard-mesh §5, batch 2): the
// wireguard adapter reads the kernel peer table and the agent
// attaches per-peer rows (public key / endpoint / byte counters /
// last handshake) to the existing OnlineIPs report. The panel
// keeps the latest rows per (user, node); the sessions endpoint
// serves the peers that are online — latest handshake no older
// than wgSessionOnlineWindow — with the device resolved by exact
// public-key lookup in the live key table.

// wgSessionOnlineWindow mirrors the adapter's online definition
// (design §5): WireGuard rekeys well inside 180s while traffic
// flows, and a silent peer's keys expire around it.
const wgSessionOnlineWindow = 180 * time.Second

type wgRichSession struct {
	InboundID string
	PubKey    string
	VirtualIP string
	Endpoint  string
	BytesIn   uint64
	BytesOut  uint64
	// LastHandshake is the peer's latest WireGuard handshake as
	// reported by the kernel; zero when the peer never handshaked.
	LastHandshake time.Time
	LastSeen      time.Time
	// UpBps / DownBps are the peer's live rates, derived in
	// setWGSessions from the counter delta between successive
	// agent reports of the same peer (same inbound + public key) —
	// the ovpnRichSession rules verbatim: Rated is false until a
	// second report, a too-soon report carries the previous rates
	// over, and a counter that went backwards reads as zero.
	UpBps   float64
	DownBps float64
	Rated   bool
}

// setWGSessions replaces one node's WireGuard rows for a user,
// deriving live rates from the previous report like
// setOVPNSessions does for OpenVPN connections.
func (s *Server) setWGSessions(userID, nodeID string, rows []wgRichSession, now time.Time) {
	s.wgSessMu.Lock()
	defer s.wgSessMu.Unlock()
	if s.wgSess == nil {
		s.wgSess = map[string]map[string][]wgRichSession{}
	}
	type peerKey struct {
		inbound string
		pub     string
	}
	prev := map[peerKey]wgRichSession{}
	for _, r := range s.wgSess[userID][nodeID] {
		prev[peerKey{r.InboundID, r.PubKey}] = r
	}
	for i := range rows {
		old, ok := prev[peerKey{rows[i].InboundID, rows[i].PubKey}]
		if !ok {
			continue
		}
		dt := now.Sub(old.LastSeen).Seconds()
		if dt < 5 {
			rows[i].UpBps, rows[i].DownBps, rows[i].Rated = old.UpBps, old.DownBps, old.Rated
			continue
		}
		rows[i].Rated = true
		if rows[i].BytesIn >= old.BytesIn {
			rows[i].UpBps = float64(rows[i].BytesIn-old.BytesIn) / dt
		}
		if rows[i].BytesOut >= old.BytesOut {
			rows[i].DownBps = float64(rows[i].BytesOut-old.BytesOut) / dt
		}
	}
	byNode := s.wgSess[userID]
	if byNode == nil {
		byNode = map[string][]wgRichSession{}
		s.wgSess[userID] = byNode
	}
	if len(rows) == 0 {
		delete(byNode, nodeID)
	} else {
		byNode[nodeID] = rows
	}
	if len(byNode) == 0 {
		delete(s.wgSess, userID)
	}
}

// listWGSessionsHandler serves GET /wireguard/sessions.
func (s *Server) listWGSessionsHandler(c *gin.Context) {
	out, err := s.wgSessionRows()
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// wgSessionRows builds the live WireGuard session rows; the
// /wireguard summary endpoint counts the same rows, so the strip's
// online-session number can never drift from the table below it.
// A row appears only while its report is fresh (onlineIPWindow)
// AND the peer's handshake is recent (wgSessionOnlineWindow): a
// peer that stopped handshaking is offline even if the agent keeps
// reporting the node. deviceId / deviceName are present only when
// the public key resolves to a live key row of the SAME user —
// key presence is the signal, like the OpenVPN rows.
func (s *Server) wgSessionRows() ([]gin.H, error) {
	out := make([]gin.H, 0)
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreWireGuard).Find(&ins).Error; err != nil {
		return nil, err
	}
	if len(ins) == 0 {
		return out, nil
	}
	inByID := map[string]store.Inbound{}
	for _, in := range ins {
		inByID[in.ID] = in
	}
	// Device attribution: live keys by public key.
	keyByPub := map[string]store.UserWGKey{}
	{
		var rows []store.UserWGKey
		if err := s.st.DB.Where("revoked_at IS NULL").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			keyByPub[r.PubKey] = r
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
	// Snapshot the stored rows, then resolve only the users that
	// actually have rows.
	type flat struct {
		userID, nodeID string
		row            wgRichSession
	}
	s.wgSessMu.Lock()
	var flats []flat
	userIDs := map[string]bool{}
	for uid, byNode := range s.wgSess {
		for nid, rows := range byNode {
			for _, r := range rows {
				flats = append(flats, flat{uid, nid, r})
				userIDs[uid] = true
			}
		}
	}
	s.wgSessMu.Unlock()
	users := map[string]store.User{}
	if len(userIDs) > 0 {
		ids := make([]string, 0, len(userIDs))
		for id := range userIDs {
			ids = append(ids, id)
		}
		var us []store.User
		if err := s.st.DB.Where("id IN ?", ids).Find(&us).Error; err != nil {
			return nil, err
		}
		for _, u := range us {
			users[u.ID] = u
		}
	}
	now := time.Now()
	for _, f := range flats {
		r := f.row
		if now.Sub(r.LastSeen) >= onlineIPWindow {
			continue // the reporting agent went quiet
		}
		if r.LastHandshake.IsZero() || now.Sub(r.LastHandshake) > wgSessionOnlineWindow {
			continue // peer no longer handshakes: offline
		}
		in, ok := inByID[r.InboundID]
		if !ok || in.NodeID != f.nodeID {
			continue
		}
		u := users[f.userID]
		row := gin.H{
			"userId": f.userID, "username": u.Username, "email": u.Email,
			"inboundId": in.ID, "inboundTag": in.Tag,
			"nodeId": f.nodeID, "nodeName": nodeNames[f.nodeID],
			"virtualIp": r.VirtualIP, "realAddr": r.Endpoint,
			"pubKey": r.PubKey, "fingerprint": wgPubFingerprint(r.PubKey),
			"bytesIn": r.BytesIn, "bytesOut": r.BytesOut,
			"lastHandshake": r.LastHandshake, "lastSeen": r.LastSeen,
		}
		if r.Rated {
			row["upBps"] = int64(r.UpBps)
			row["downBps"] = int64(r.DownBps)
		}
		if key, ok := keyByPub[r.PubKey]; ok && key.UserID == f.userID {
			row["deviceId"] = key.DeviceID
			row["deviceName"] = key.DeviceName
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i]["inboundTag"] != out[j]["inboundTag"] {
			return out[i]["inboundTag"].(string) < out[j]["inboundTag"].(string)
		}
		if out[i]["username"] != out[j]["username"] {
			return out[i]["username"].(string) < out[j]["username"].(string)
		}
		return out[i]["virtualIp"].(string) < out[j]["virtualIp"].(string)
	})
	return out, nil
}
