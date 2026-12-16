package panel

import (
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// Game client config endpoint (design docs/design/game-acceleration.md
// D7): GET /sub/game/:token?format=singbox. The token is the user's
// GameToken, independent of the subscription token — resetting one
// never touches the other (and resetting the game token also rotates
// the derived credential, batch 1, so downloaded configs die too).
// singbox is the only format in v1. Users who cannot be served get a
// reason placeholder config in the same style as the subscription's
// reasonNode, so the client shows why instead of an empty list.
//
// Device counting follows D7's HWID path with the GameDevices cap
// (batch 5): a served fetch registers the device in the game scope
// of the shared device table (see checkGameDevice); over the cap the
// endpoint answers with the device-limit reason placeholder instead
// of nodes. Requests without an HWID are served, exactly as on the
// subscription path — the client cannot be told apart.

// gameSubscription serves /sub/game/:token.
func (s *Server) gameSubscription(c *gin.Context) {
	if !s.subEnabled() {
		c.String(http.StatusNotFound, "404 page not found")
		return
	}
	if !s.subLimit.Allow(clientIP(c.Request)) {
		c.String(http.StatusTooManyRequests, "too many requests")
		return
	}
	tok := c.Param("token")
	if len(tok) < 16 {
		s.noteSubEnum(clientIP(c.Request))
		c.String(http.StatusNotFound, "404 page not found")
		return
	}
	if f := c.Query("format"); f != "" && f != "singbox" {
		c.String(http.StatusBadRequest, "unknown format")
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "game_token = ? AND is_service = ?", tok, false).Error; err != nil {
		s.noteSubEnum(clientIP(c.Request))
		c.String(http.StatusNotFound, "404 page not found")
		return
	}
	nodes, services, reason := s.gameConfigFor(&u)
	if reason == "" && !s.checkGameDevice(&u, c.Request) {
		reason = fmt.Sprintf("设备数已达上限（%d 台），请在用户中心移除旧设备", gameDeviceLimit(&u))
	}
	if reason != "" {
		nodes, services = []sub.Node{reasonNode(reason)}, nil
	}
	body, err := sub.RenderGameSingbox(nodes, services)
	if err != nil {
		serverError(c, err)
		return
	}
	info := sub.Info{Title: s.st.GetSetting("site_title", "Polaris"), Username: u.Username,
		URL: s.requestBase(c.Request) + "/sub/game/" + tok}
	s.subHeaders(c, info)
	c.Header("Cache-Control", "no-store")
	c.Header("content-disposition", "attachment; filename=\"polaris-game.json\"")
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

// gameConfigFor resolves what u's game config should contain: the
// reachable game nodes and the directory services their rules are
// built from, or a one-line reason when u cannot be served at all.
func (s *Server) gameConfigFor(u *store.User) (nodes []sub.Node, services []model.GameService, reason string) {
	if !s.gameAccelEnabled() {
		return nil, nil, "游戏加速功能未启用"
	}
	now := time.Now().UTC()
	switch {
	case u.GameBillingMode == "":
		return nil, nil, "账号未开通游戏加速"
	case u.Status == "disabled":
		return nil, nil, "账号已停用"
	case u.Status == "expired" || (u.ExpireAt != nil && now.After(*u.ExpireAt)):
		return nil, nil, "账号已到期，请联系管理员续期"
	case u.BannedUntil != nil && u.BannedUntil.After(now):
		return nil, nil, "设备数超限，暂时封禁中"
	case u.GameBillingMode != "traffic" && u.GameBillingMode != "time":
		return nil, nil, "游戏权益异常，请联系管理员"
	case u.GameExpireAt != nil && now.After(*u.GameExpireAt):
		return nil, nil, "游戏权益已到期，请联系管理员续期"
	case gameExhausted(u, now) && u.GameBillingMode == "time":
		return nil, nil, "游戏时长已用完，请联系管理员"
	case gameExhausted(u, now):
		return nil, nil, "游戏流量已用完，请联系管理员"
	}
	nodes, services, err := s.gameSubNodes(u)
	if err != nil {
		s.log.Warn("game config node expansion failed", "user", u.ID, "err", err)
		return nil, nil, "游戏节点暂不可用，请稍后再试"
	}
	if len(nodes) == 0 {
		return nil, nil, "暂无可用的游戏节点，请联系管理员"
	}
	return nodes, services, ""
}

// gameReach is one game node u could be served by: its role row, the
// node itself and the game-protocol inbound carrying the game traffic.
type gameReach struct {
	role store.NodeGame
	node store.Node
	in   store.Inbound
}

// gameReachableNodes lists every game node reachable for u. A node is
// reachable when its game role is on, its game inbound is an enabled
// game-protocol inbound of that node, and the coverage check passes — the
// same conditions under which spec delivery would push u's shadow
// identity to it. For time-mode users the node must additionally have
// advertised game-time-v1 and the inbound's protocol must have a
// session source: fail-closed, exactly as in spec delivery
// (D6) — a config pointing at a node that cannot meter sessions
// would hand out unbillable time.
func (s *Server) gameReachableNodes(u *store.User) ([]gameReach, error) {
	var rows []store.NodeGame
	if err := s.st.DB.Where("enabled = ? AND disabled = ?", true, false).Find(&rows).Error; err != nil {
		return nil, err
	}
	var out []gameReach
	for i := range rows {
		ng := &rows[i]
		if ng.InboundID == "" || !gameCovers(u.GameServices.V, ng.Services.V) {
			continue
		}
		var node store.Node
		if err := s.st.DB.First(&node, "id = ?", ng.NodeID).Error; err != nil {
			continue
		}
		var in store.Inbound
		if err := s.st.DB.First(&in, "id = ? AND node_id = ?", ng.InboundID, ng.NodeID).Error; err != nil {
			continue
		}
		if !in.Enabled || !model.GameProtocolSupported(in.Protocol.V.Type) {
			continue
		}
		if u.GameBillingMode == "time" &&
			(!contains(node.AgentFeatures.V, model.GameTimeFeature) ||
				!model.GameSessionProtocolSupported(in.Protocol.V.Type)) {
			continue
		}
		out = append(out, gameReach{role: *ng, node: node, in: in})
	}
	return out, nil
}

// gameSubNodes expands every reachable game node for u into a client
// node carrying u's game credential, plus the directory services the
// config's rules must cover: the intersection of the entitlement's
// services with what the reachable nodes serve (empty on either side
// = unrestricted, D3).
func (s *Server) gameSubNodes(u *store.User) ([]sub.Node, []model.GameService, error) {
	reach, err := s.gameReachableNodes(u)
	if err != nil {
		return nil, nil, err
	}
	shadow := *u
	shadow.Password = gameCredential(s.cfg.SecretKey, u.ID, u.GameCredentialVersion)
	shadow.SSSeed = gameSSSeed(s.cfg.SecretKey, u.ID, u.GameCredentialVersion)
	catalog := s.gameCatalog()
	covered := map[string]bool{}
	var nodes []sub.Node
	usedNames := map[string]int{}
	for i := range reach {
		r := &reach[i]
		node, in := r.node, r.in
		m := s.toModelInbound(&in)
		n := s.clientNode(&m, &node, &shadow)
		n.Name = orDefault(node.Name, node.ID)
		if k := usedNames[n.Name]; k > 0 {
			n.Name = fmt.Sprintf("%s (%d)", n.Name, k+1)
		}
		usedNames[n.Name]++
		n.Region = node.Region
		nodes = append(nodes, n)
		for _, key := range coveredServiceKeys(u.GameServices.V, r.role.Services.V, catalog) {
			covered[key] = true
		}
	}
	var services []model.GameService
	for _, svc := range catalog {
		if covered[svc.Key] {
			services = append(services, svc)
		}
	}
	return nodes, services, nil
}

// coveredServiceKeys resolves the service keys a user/node pair
// covers: the node's services intersected with the entitlement's,
// where an empty list means the whole catalogue side is unrestricted.
func coveredServiceKeys(userServices, nodeServices []string, catalog []model.GameService) []string {
	var keys []string
	for _, svc := range catalog {
		if len(userServices) > 0 && !contains(userServices, svc.Key) {
			continue
		}
		if len(nodeServices) > 0 && !contains(nodeServices, svc.Key) {
			continue
		}
		keys = append(keys, svc.Key)
	}
	return keys
}
