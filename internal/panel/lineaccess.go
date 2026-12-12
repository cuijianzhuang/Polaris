package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Dedicated-line entry access control (design:
// docs/design/line-node-access.md, batch 2). A line provider (first:
// MKCloud's WHMCS provincewhitelist module) gates a line's entry by
// source: province mode or an IP whitelist. The panel stores only the
// per-node API endpoint and sealed key; the provider's state is read
// live on every view and mutated through the same five actions the
// provider documents — no state is cached or mirrored here.

// lineAccessUA is a browser user agent: the provider's edge answers
// script user agents with an empty 403 before the request ever
// reaches the API (verified live 2026-12-12).
const lineAccessUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

var lineAccessHTTPClient = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type lineProvince struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type lineAccessState struct {
	Mode            string         `json:"mode"`
	Province        string         `json:"province"`
	Provinces       []lineProvince `json:"provinces"`
	Whitelist       []string       `json:"whitelist"`
	Count           int            `json:"count"`
	Limit           int            `json:"limit"`
	AllowedPrefixes []int          `json:"allowedPrefixes"`
}

type lineVendorReply struct {
	state     *lineAccessState
	removedIP string
}

type lineVendorEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Mode            string            `json:"mode"`
		Province        string            `json:"province"`
		IPList          []string          `json:"iplist"`
		Entries         []json.RawMessage `json:"entries"`
		Count           int               `json:"count"`
		Limit           int               `json:"limit"`
		AllowedPrefixes []int             `json:"allowed_prefixes"`
		Provinces       []lineProvince    `json:"provinces"`
		RemovedIP       string            `json:"removed_ip"`
	} `json:"data"`
	RemovedIP string `json:"removed_ip"`
}

// lineEntryIP normalizes one whitelist entry: the provider has been
// seen returning plain strings; object forms carry the address in an
// ip (or cidr) field.
func lineEntryIP(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		IP   string `json:"ip"`
		CIDR string `json:"cidr"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.IP != "" {
			return obj.IP
		}
		return obj.CIDR
	}
	return ""
}

func (s *Server) callLineAccess(ctx context.Context, apiURL, apiKey, action string, params map[string]any) (*lineVendorReply, error) {
	body := map[string]any{"api": 1, "api_action": action}
	for k, v := range params {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", apiKey)
	req.Header.Set("User-Agent", lineAccessUA)
	resp, err := lineAccessHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("专线商接口不可达：%v", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var env lineVendorEnvelope
	if err := json.Unmarshal(respBody, &env); err != nil {
		return nil, fmt.Errorf("专线商接口返回异常（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || env.Code != 0 {
		msg := env.Msg
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, errors.New(msg)
	}
	state := &lineAccessState{
		Mode:            env.Data.Mode,
		Province:        env.Data.Province,
		Provinces:       env.Data.Provinces,
		Limit:           env.Data.Limit,
		AllowedPrefixes: env.Data.AllowedPrefixes,
	}
	for _, e := range env.Data.Entries {
		if ip := lineEntryIP(e); ip != "" {
			state.Whitelist = append(state.Whitelist, ip)
		}
	}
	if len(state.Whitelist) == 0 {
		state.Whitelist = append(state.Whitelist, env.Data.IPList...)
	}
	if state.Whitelist == nil {
		state.Whitelist = []string{}
	}
	if state.Provinces == nil {
		state.Provinces = []lineProvince{}
	}
	if state.AllowedPrefixes == nil {
		state.AllowedPrefixes = []int{}
	}
	state.Count = len(state.Whitelist)
	removed := env.Data.RemovedIP
	if removed == "" {
		removed = env.RemovedIP
	}
	return &lineVendorReply{state: state, removedIP: removed}, nil
}

func (s *Server) lineAccessRow(nodeID string) *store.NodeLineAccess {
	var row store.NodeLineAccess
	if err := s.st.DB.First(&row, "node_id = ?", nodeID).Error; err != nil {
		return nil
	}
	return &row
}

func (s *Server) fetchLineAccessState(ctx context.Context, row *store.NodeLineAccess) (*lineAccessState, error) {
	rep, err := s.callLineAccess(ctx, row.APIURL, s.st.Box.MustOpen(row.APIKey), "get_provinces", nil)
	if err != nil {
		return nil, err
	}
	return rep.state, nil
}

func (s *Server) registerLineAccessRoutes(p *gin.RouterGroup) {
	p.GET("/nodes/:id/line-access", s.getLineAccess)
	p.PUT("/nodes/:id/line-access/config", s.requireSudo, s.putLineAccessConfig)
	p.DELETE("/nodes/:id/line-access/config", s.requireSudo, s.deleteLineAccessConfig)
	p.POST("/nodes/:id/line-access/province", s.postLineAccessProvince)
	p.POST("/nodes/:id/line-access/whitelist", s.postLineAccessWhitelist)
	p.DELETE("/nodes/:id/line-access/whitelist", s.deleteLineAccessWhitelist)
}

func (s *Server) lineAccessNode(c *gin.Context) (*store.Node, bool) {
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return nil, false
	}
	return &n, true
}

func lineAccessConfigView(row *store.NodeLineAccess) gin.H {
	if row == nil {
		return gin.H{"configured": false}
	}
	return gin.H{"configured": true, "apiUrl": row.APIURL, "hasKey": row.APIKey != "", "enabled": row.Enabled}
}

// getLineAccess is GET /nodes/:id/line-access: the stored config
// (never the key) plus the provider's live state when configured.
func (s *Server) getLineAccess(c *gin.Context) {
	n, ok := s.lineAccessNode(c)
	if !ok {
		return
	}
	row := s.lineAccessRow(n.ID)
	resp := lineAccessConfigView(row)
	if row != nil && row.Enabled {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
		defer cancel()
		state, err := s.fetchLineAccessState(ctx, row)
		if err != nil {
			resp["stateError"] = err.Error()
		} else {
			resp["state"] = state
		}
	}
	c.JSON(http.StatusOK, resp)
}

// putLineAccessConfig is PUT /nodes/:id/line-access/config. The
// candidate endpoint and key are proven against the provider before
// anything is saved, so a bad config never lands (design D10).
func (s *Server) putLineAccessConfig(c *gin.Context) {
	n, ok := s.lineAccessNode(c)
	if !ok {
		return
	}
	var req struct {
		APIURL  string `json:"apiUrl"`
		APIKey  string `json:"apiKey"`
		Enabled *bool  `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	u, err := url.Parse(strings.TrimSpace(req.APIURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		badRequest(c, errors.New("API 地址必须是完整的 http(s) 链接"))
		return
	}
	existing := s.lineAccessRow(n.ID)
	key := strings.TrimSpace(req.APIKey)
	keyChanged := key != ""
	if !keyChanged {
		if existing == nil || existing.APIKey == "" {
			badRequest(c, errors.New("请填写 API Key"))
			return
		}
		key = s.st.Box.MustOpen(existing.APIKey)
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	if _, err := s.callLineAccess(ctx, u.String(), key, "get_provinces", nil); err != nil {
		badRequest(c, fmt.Errorf("专线商校验未通过：%v", err))
		return
	}
	enabled := true
	if existing != nil {
		enabled = existing.Enabled
	}
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	row := &store.NodeLineAccess{NodeID: n.ID, APIURL: u.String(), Enabled: enabled, UpdatedAt: time.Now()}
	if keyChanged || existing == nil {
		row.APIKey = s.st.Box.Seal(key)
	} else {
		row.APIKey = existing.APIKey
	}
	if err := s.st.DB.Save(row).Error; err != nil {
		dbError(c, err)
		return
	}
	detail := "接入地址 " + u.Host + "，密钥" + map[bool]string{true: "已更新", false: "未变更"}[keyChanged]
	s.auditCtx(c, "node.line_access.config", n.Name, detail)
	c.JSON(http.StatusOK, lineAccessConfigView(row))
}

func (s *Server) deleteLineAccessConfig(c *gin.Context) {
	n, ok := s.lineAccessNode(c)
	if !ok {
		return
	}
	if err := s.st.DB.Delete(&store.NodeLineAccess{}, "node_id = ?", n.ID).Error; err != nil {
		dbError(c, err)
		return
	}
	s.auditCtx(c, "node.line_access.config_delete", n.Name, "")
	c.JSON(http.StatusOK, gin.H{"configured": false})
}

// lineAccessActive resolves the configured, enabled row for a
// mutation, answering the request itself when there is none.
func (s *Server) lineAccessActive(c *gin.Context) (*store.Node, *store.NodeLineAccess, bool) {
	n, ok := s.lineAccessNode(c)
	if !ok {
		return nil, nil, false
	}
	row := s.lineAccessRow(n.ID)
	if row == nil || !row.Enabled {
		badRequest(c, errors.New("该节点未配置专线接入（或已停用）"))
		return nil, nil, false
	}
	return n, row, true
}

func lineAccessVendorError(c *gin.Context, err error) {
	c.JSON(http.StatusBadGateway, gin.H{"error": "专线商接口：" + err.Error()})
}

// postLineAccessProvince is POST /nodes/:id/line-access/province:
// set the province, which switches the provider to province mode.
func (s *Server) postLineAccessProvince(c *gin.Context) {
	n, row, ok := s.lineAccessActive(c)
	if !ok {
		return
	}
	var req struct {
		Province string `json:"province"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Province) == "" {
		badRequest(c, errors.New("请选择省份"))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()
	key := s.st.Box.MustOpen(row.APIKey)
	if _, err := s.callLineAccess(ctx, row.APIURL, key, "set_province", map[string]any{"province": strings.TrimSpace(req.Province)}); err != nil {
		lineAccessVendorError(c, err)
		return
	}
	s.auditCtx(c, "node.line_access.province", n.Name, "切换省白模式："+strings.TrimSpace(req.Province))
	state, err := s.fetchLineAccessState(ctx, row)
	if err != nil {
		lineAccessVendorError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"state": state})
}

// normalizeLineIP accepts a bare IPv4 address or its /32 form; the
// product line this serves takes single addresses only.
func normalizeLineIP(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("IP 不能为空")
	}
	if strings.Contains(raw, "/") {
		p, err := netip.ParsePrefix(raw)
		if err != nil || !p.Addr().Is4() || p.Bits() != 32 {
			return "", errors.New("只接受单个 IPv4 地址（/32）")
		}
		return p.Addr().String(), nil
	}
	a, err := netip.ParseAddr(raw)
	if err != nil || !a.Is4() {
		return "", errors.New("只接受 IPv4 地址")
	}
	return a.String(), nil
}

// postLineAccessWhitelist is POST /nodes/:id/line-access/whitelist:
// add one entry, which switches the provider to IP mode. A full list
// makes the provider evict its oldest entry; the eviction is passed
// through in the response and the audit detail.
func (s *Server) postLineAccessWhitelist(c *gin.Context) {
	n, row, ok := s.lineAccessActive(c)
	if !ok {
		return
	}
	var req struct {
		IP string `json:"ip"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	ip, err := normalizeLineIP(req.IP)
	if err != nil {
		badRequest(c, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()
	key := s.st.Box.MustOpen(row.APIKey)
	rep, err := s.callLineAccess(ctx, row.APIURL, key, "add_whitelist", map[string]any{"ip": ip})
	if err != nil {
		lineAccessVendorError(c, err)
		return
	}
	detail := "添加白名单 " + ip + "（IP 模式）"
	resp := gin.H{}
	if rep.removedIP != "" {
		detail += "，名单已满顶掉最早条目 " + rep.removedIP
		resp["removedIp"] = rep.removedIP
	}
	s.auditCtx(c, "node.line_access.whitelist_add", n.Name, detail)
	state, err := s.fetchLineAccessState(ctx, row)
	if err != nil {
		lineAccessVendorError(c, err)
		return
	}
	resp["state"] = state
	c.JSON(http.StatusOK, resp)
}

// deleteLineAccessWhitelist is DELETE /nodes/:id/line-access/whitelist?ip=.
func (s *Server) deleteLineAccessWhitelist(c *gin.Context) {
	n, row, ok := s.lineAccessActive(c)
	if !ok {
		return
	}
	ip, err := normalizeLineIP(c.Query("ip"))
	if err != nil {
		badRequest(c, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()
	key := s.st.Box.MustOpen(row.APIKey)
	if _, err := s.callLineAccess(ctx, row.APIURL, key, "delete_whitelist", map[string]any{"ip": ip}); err != nil {
		lineAccessVendorError(c, err)
		return
	}
	s.auditCtx(c, "node.line_access.whitelist_delete", n.Name, "删除白名单 "+ip)
	state, err := s.fetchLineAccessState(ctx, row)
	if err != nil {
		lineAccessVendorError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"state": state})
}
