package panel

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// --- certificates ---

func (s *Server) listCerts(c *gin.Context) {
	var cs []store.Certificate
	s.st.DB.Order("domain").Find(&cs)
	type view struct {
		store.Certificate
		UsedBy int `json:"usedBy"`
	}
	out := make([]view, 0, len(cs))
	for _, x := range cs {
		out = append(out, view{Certificate: x, UsedBy: len(s.nodesUsingCert(x.ID))})
	}
	c.JSON(http.StatusOK, out)
}

// createCert uploads a PEM pair (manual), issues self-signed, or requests ACME.
func (s *Server) createCert(c *gin.Context) {
	var req struct {
		Domain    string `json:"domain" binding:"required"`
		Provider  string `json:"provider"`  // manual / selfsigned / acme
		Challenge string `json:"challenge"` // acme: "" (auto) / dns / http
		NodeID    string `json:"nodeId"`    // acme http: node that answers
		Cert      string `json:"cert"`
		Key       string `json:"key"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	var out *store.Certificate
	var err error
	switch req.Provider {
	case "manual":
		if _, err := tls.X509KeyPair([]byte(req.Cert), []byte(req.Key)); err != nil {
			badRequest(c, fmt.Errorf("invalid certificate/key: %w", err))
			return
		}
		exp, _ := pki.ParseCertExpiry([]byte(req.Cert))
		out = &store.Certificate{ID: store.NewID(), Domain: req.Domain, Provider: "manual", Cert: req.Cert,
			Key: s.st.Box.Seal(req.Key), ExpireAt: &exp}
		err = s.st.DB.Create(out).Error
	case "acme":
		out, err = s.issueACME(req.Domain, nil, acmeOpts{Challenge: req.Challenge, NodeID: req.NodeID})
	default:
		out, err = s.issueSelfSigned(req.Domain)
	}
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "cert.create", req.Domain, out.Provider)
	c.JSON(http.StatusCreated, out)
}

func (s *Server) deleteCert(c *gin.Context) {
	id := c.Param("id")
	if n := len(s.nodesUsingCert(id)); n > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "证书仍被入站或网站使用"})
		return
	}
	s.st.DB.Delete(&store.Certificate{}, "id = ?", id)
	s.auditCtx(c, "cert.delete", id, "")
	c.Status(http.StatusNoContent)
}

func (s *Server) renewCert(c *gin.Context) {
	var cert store.Certificate
	if err := s.st.DB.First(&cert, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	if err := s.renewCertificate(&cert); err != nil {
		badRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, cert)
}

// --- settings ---

var secretSettings = map[string]bool{"acme_cf_token": true, "cdn_cf_token": true, "tg_token": true, "github_client_secret": true,
	"backup_passphrase": true, "backup_webdav_pass": true, "backup_s3_secret_key": true, "backup_gist_token": true,
	"shop_epay_key": true, "shop_usdt_apikey": true, "smtp_password": true, "shodan_api_key": true,
	"resend_api_key": true, "cf_mail_api_token": true, "client_dist_token": true}

// sudoSettings change who can sign in, or hold credentials: saving them
// needs a recent re-verification (secrets only when a new value is set).
var sudoSettings = map[string]bool{"login_allowlist": true, "tg_api_base": true, // the bot token is sent there, and its replies act as admin commands
	"login_ban_failures": true, "github_client_id": true, "audit_changes": true,
	"backup_webdav_url": true, "backup_webdav_user": true, "backup_s3_endpoint": true, "backup_s3_bucket": true, "backup_s3_access_key": true, "backup_tg": true,
	"backup_gist": true, "backup_gist_token": true,
	"smtp_host": true, "smtp_port": true, "smtp_security": true, "smtp_user": true, "smtp_from": true, "mail_admin_to": true, "backup_store": true,
	"mail_provider": true, "resend_from": true, "cf_mail_account_id": true, "cf_mail_from": true,
	"shop_epay_url": true, "shop_epay_pid": true, "shop_usdt_address": true, "shop_usdt_evm_address": true, "shop_usdt_chains": true,
	"shop_usdt_rpc_bsc": true, "shop_usdt_rpc_polygon": true, "shop_usdt_rpc_arbitrum": true} // where payments go, and who confirms them

var editableSettings = map[string]bool{
	"site_title": true, "reality_scan_candidates": true, "expire_warn_days": true, "sub_name_template": true, "sub_update_interval": true, "ip_ban_minutes": true,
	"acme_email": true, "acme_cf_token": true, "cdn_cf_token": true, "acme_directory": true, "acme_http_port": true, "github_client_id": true, "github_client_secret": true, "default_xray": true, "default_singbox": true, "default_strongswan": true, "default_openvpn": true, "default_wireguard": true, "ovpn_max_devices_per_user": true,
	"converter_mode": true, "converter_backend": true, "converter_config": true, "converter_params": true,
	"converter_for_users": true, "sub_operators": true, "sub_apply_ops_users": true, "allow_private_sources": true,
	"tg_enabled": true, "tg_token": true, "tg_api_base": true, "tg_notify_users": true,
	"backup_schedule": true, "backup_hour": true, "backup_keep": true, "backup_tg": true,
	"backup_passphrase": true, "backup_webdav_url": true, "backup_webdav_user": true, "backup_webdav_pass": true,
	"backup_gist": true, "backup_gist_token": true,
	"backup_s3_endpoint": true, "backup_s3_region": true, "backup_s3_bucket": true, "backup_s3_prefix": true, "backup_s3_access_key": true, "backup_s3_secret_key": true,
	"backup_store": true, "backup_s3_path_style": true,
	"smtp_host": true, "smtp_port": true, "smtp_security": true, "smtp_user": true, "smtp_password": true, "smtp_from": true, "smtp_from_name": true,
	"mail_notify_users": true, "mail_notify_admin": true, "mail_admin_to": true,
	"mail_provider": true, "resend_api_key": true, "resend_from": true, "resend_from_name": true,
	"cf_mail_account_id": true, "cf_mail_api_token": true, "cf_mail_from": true, "cf_mail_from_name": true,
	"shodan_api_key": true,
	"probe_enabled":  true, "media_check_enabled": true, "unlock_enabled": true, "unlock_public_enabled": true, "media_check_interval_hours": true, "media_check_portal": true, "status_page": true, "status_title": true, "status_note": true, "status_show_traffic": true, "status_show_cost": true, "status_service_only": true, "probe_public_carriers": true, "game_accel_enabled": true, "game_custom_services": true, "game_removed_builtins": true,
	"tickets_enabled": true, "ticket_max_open": true, "ticket_autoclose_days": true,
	"portal_email_register": true, "register_email_domains": true, "register_trial_plan": true, "register_ip_daily": true,
	"register_password": true, "user_nodes_mode": true, "panel_member_login": true, "portal_public_url": true, "sso_user_login": true,
	"remind_expire_days": true, "remind_usage_pct": true, "tg_daily_report": true, "tg_daily_report_hour": true,
	"unlock_custom_domains": true, "unlock_service_domains": true, "unlock_route_templates": true, "unlock_service_names": true, "unlock_service_probes": true, "sub_enabled": true, "sub_base_url": true, "sub_title": true, "sub_support_url": true, "sub_show_info": true, "sub_announce": true,
	"sub_routing_enabled": true, "sub_routing_rules": true, "sub_show_bot": true, "portal_enabled": true, "sub_show_rate": true, "traffic_spike_factor": true, "traffic_spike_min_gb": true, "traffic_spike_new_pct": true, "abuse_churn_ips_24h": true, "abuse_geo_countries": true, "abuse_sub_ips_24h": true, "abuse_sub_uas_24h": true, "abuse_p2p_dst_1h": true, "abuse_p2p_hours_24h": true, "resource_alert_enabled": true, "resource_alert_cpu": true, "resource_alert_mem": true, "resource_alert_disk": true, "resource_alert_minutes": true, "ovpn_cert_alert_enabled": true, "ovpn_max_devices_per_user": true, "login_allowlist": true, "login_ban_failures": true,
	"inbound_probe": true, "audit_changes": true, "sub_host_strict": true,
	"tpl_traffic_warn": true, "tpl_expire_warn": true, "tpl_user_limited": true, "tpl_user_expired": true, "tpl_user_active": true,
	"sub_scheme": true, "github_mirror": true, "sub_skip_cert": true, "sub_force_udp": true,
	"geodata_cron": true, "geodata_outbound": true, "geodata_assets": true, "ip_limit_trusted": true,
	"auto_update": true, "auto_update_hour": true, "update_notify_chat": true,
	"shop_enabled": true, "shop_web_enabled": true, "shop_auto_create": true, "shop_user_rename": true, "shop_user_prefix": true, "shop_order_minutes": true, "shop_stars": true,
	"shop_epay_url": true, "shop_epay_pid": true, "shop_epay_key": true, "shop_epay_types": true,
	"shop_epay_enabled": true, "shop_usdt_enabled": true, "shop_code_enabled": true, "shop_epay_disabled_types": true,
	"shop_usdt_address": true, "shop_usdt_apikey": true, "shop_usdt_evm_address": true, "shop_usdt_chains": true,
	"shop_usdt_rpc_bsc": true, "shop_usdt_rpc_polygon": true, "shop_usdt_rpc_arbitrum": true, "shop_terms": true, "shop_support": true,
	"ddns_auto_provider": true, "ddns_auto_zone": true, "ddns_auto_family": true, "ddns_auto_address": true,
	"usage_stats":         true,
	"client_dist_enabled": true, "client_dist_repo": true, "client_dist_token": true,
}

// Report effective switch defaults only for absent rows. Explicit values,
// including empty strings and "0", have their own runtime meaning.
var switchSettingDefaults = map[string]string{
	"tg_enabled": "false", "tg_notify_users": "true", "tg_daily_report": "true",
	"mail_notify_users": "true", "mail_notify_admin": "true",
	"backup_tg": "false", "backup_s3_path_style": "true",
	"probe_enabled": "true", "media_check_enabled": "true", "unlock_enabled": "true", "unlock_public_enabled": "false", "media_check_portal": "true", "status_page": "false", "status_show_traffic": "false", "status_show_cost": "false", "status_service_only": "false", "probe_public_carriers": "false", "game_accel_enabled": "false", "client_dist_enabled": "false",
	"tickets_enabled": "false", "portal_enabled": "false", "portal_email_register": "false", "register_password": "false", "panel_member_login": "false", "sso_user_login": "false",
	"sub_update_interval": "1", "sub_enabled": "true", "sub_routing_enabled": "false", "sub_show_bot": "true", "sub_show_rate": "true", "sub_host_strict": "1",
	"converter_for_users": "false", "sub_apply_ops_users": "false", "allow_private_sources": "false", "sub_skip_cert": "false", "sub_force_udp": "false",
	"audit_changes": "false", "inbound_probe": "true",
	"resource_alert_enabled":  "true",
	"ovpn_cert_alert_enabled": "true",
	"usage_stats":             "true",
	"shop_enabled":            "false", "shop_web_enabled": "false", "shop_auto_create": "true", "shop_user_rename": "true", "shop_stars": "false",
	"shop_epay_enabled": "true", "shop_usdt_enabled": "true", "shop_code_enabled": "true",
	"ddns_auto_address": "true",
}

func (s *Server) getSettings(c *gin.Context) {
	var all []store.Setting
	if err := s.st.DB.Find(&all).Error; err != nil {
		serverError(c, err)
		return
	}
	out := map[string]any{}
	for _, st := range all {
		if !editableSettings[st.Key] {
			continue
		}
		if secretSettings[st.Key] {
			out[st.Key+"_set"] = st.Value != ""
			continue
		}
		out[st.Key] = st.Value
	}
	out["admin_path"] = s.cfg.AdminPath
	for key, value := range switchSettingDefaults {
		if _, exists := out[key]; !exists {
			out[key] = value
		}
	}
	if _, exists := out["shop_epay_disabled_types"]; !exists {
		out["shop_epay_disabled_types"] = "[]"
	}
	out["public_url"] = s.cfg.PublicURL
	out["agent_url"] = s.agentURL()
	out["ca_sha256"] = s.ca.Fingerprint()
	out["version"] = Version
	var unlockBackends, unlockConsumers int64
	s.st.DB.Model(&store.NodeUnlock{}).Where("backend_enabled = ?", true).Count(&unlockBackends)
	var unlockRows []store.NodeUnlock
	s.st.DB.Find(&unlockRows)
	for i := range unlockRows {
		if len(unlockRoutesOf(&unlockRows[i])) > 0 {
			unlockConsumers++
		}
	}
	var unlockClients int64
	s.st.DB.Model(&store.UnlockClient{}).Count(&unlockClients)
	out["unlock_backends"] = unlockBackends
	{
		effDomains := map[string][]string{}
		for _, svc := range s.unlockServiceKeys() {
			effDomains[svc] = s.unlockDomainsFor(svc, nil)
		}
		type customSvc struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		}
		customs := []customSvc{} // never nil: the settings page parses this as a JSON array; a nil slice marshals to "null" and crashes it
		names := s.unlockCustomServiceNames()
		keys := make([]string, 0, len(names))
		for k := range names {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			customs = append(customs, customSvc{Key: k, Name: names[k]})
		}
		if b, err := json.Marshal(customs); err == nil {
			out["unlock_services_custom"] = string(b)
		}
		if b, err := json.Marshal(s.unlockServiceProbes()); err == nil {
			out["unlock_probes_effective"] = string(b)
		}
		if b, err := json.Marshal(effDomains); err == nil {
			out["unlock_domains_effective"] = string(b)
		}
		if b, err := json.Marshal(s.unlockRouteTemplates()); err == nil {
			out["unlock_templates_effective"] = string(b)
		}
		builtinDomains := map[string][]string{}
		for _, svc := range model.UnlockServiceKeys {
			builtinDomains[svc] = model.UnlockDomainsFor(svc, nil)
		}
		if b, err := json.Marshal(builtinDomains); err == nil {
			out["unlock_domains_builtin"] = string(b)
		}
		if b, err := json.Marshal(builtinRouteTemplates); err == nil {
			out["unlock_templates_builtin"] = string(b)
		}
	}
	out["unlock_consumers"] = unlockConsumers
	out["unlock_clients"] = unlockClients
	out["acme_ready"] = s.acmeConfigured()
	out["acme_http_ready"] = s.acmeHTTPReady()
	out["portal_url"] = s.portalURL()
	c.JSON(http.StatusOK, out)
}

func (s *Server) putSettings(c *gin.Context) {
	var req map[string]string
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if _, ok := req["license_server"]; ok {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "授权服务器不支持通过面板修改"})
		return
	}
	// Clearing the backup passphrase is explicit: an empty secret value in
	// this API means "unchanged", so the UI sends backup_passphrase_clear
	// instead. It needs a recent re-verification, like setting a new one,
	// and a new value in the same request wins over the clear.
	clearBackupPass := req["backup_passphrase_clear"] == "true" && req["backup_passphrase"] == ""
	delete(req, "backup_passphrase_clear")
	if clearBackupPass && !s.sudoOK(c) {
		sudoRequired(c)
		return
	}
	for k, v := range req {
		if editableSettings[k] && (sudoSettings[k] || secretSettings[k] && v != "") && !s.sudoOK(c) {
			if cur := s.st.GetSetting(k, ""); sudoSettings[k] && cur == v {
				continue // unchanged: the settings form sends every field
			}
			sudoRequired(c)
			return
		}
	}
	for k, v := range req {
		if err := validatePaymentSetting(k, v); err != nil {
			badRequest(c, err)
			return
		}
	}
	for _, k := range []string{"unlock_service_domains", "unlock_route_templates", "unlock_service_names", "unlock_service_probes"} {
		if v, ok := req[k]; ok {
			normalized, err := validateUnlockMaintained(k, v)
			if err != nil {
				badRequest(c, err)
				return
			}
			req[k] = normalized
		}
	}
	if v, ok := req["game_custom_services"]; ok {
		normalized, err := validateGameCustomServices(v)
		if err != nil {
			badRequest(c, err)
			return
		}
		req["game_custom_services"] = normalized
	}
	if v, ok := req["game_removed_builtins"]; ok {
		normalized, err := validateGameRemovedBuiltins(v)
		if err != nil {
			badRequest(c, err)
			return
		}
		req["game_removed_builtins"] = normalized
	}
	if v, ok := req["update_notify_chat"]; ok {
		if m := strings.TrimSpace(v); m != "" {
			if id, err := strconv.ParseInt(m, 10, 64); err != nil || id == 0 {
				badRequest(c, errors.New("版本通知群组应为群组 ID（负数），把机器人拉进群后在群里发送 /chatid 获取"))
				return
			}
		}
	}
	if v, ok := req["github_mirror"]; ok {
		m := strings.TrimSpace(v)
		if m != "" && !strings.HasPrefix(m, "https://") {
			badRequest(c, errors.New("GitHub 镜像必须使用 https://：镜像只加速软件包下载，校验和始终从 GitHub 官方获取"))
			return
		}
	}
	if v, ok := req["user_nodes_mode"]; ok {
		switch strings.TrimSpace(v) {
		case "off", "approval", "open":
		default:
			badRequest(c, errors.New("user_nodes_mode 应为 off、approval 或 open"))
			return
		}
	}
	if v, ok := req["resource_alert_enabled"]; ok && v != "true" && v != "false" {
		badRequest(c, errors.New("资源告警开关应为 true 或 false"))
		return
	}
	if v, ok := req["ovpn_cert_alert_enabled"]; ok && v != "true" && v != "false" {
		badRequest(c, errors.New("OpenVPN 证书到期告警开关应为 true 或 false"))
		return
	}
	if v, ok := req["ovpn_max_devices_per_user"]; ok {
		if _, err := strconv.Atoi(strings.TrimSpace(v)); err != nil {
			badRequest(c, errors.New("ovpn_max_devices_per_user 应为整数（0 或负数表示不限）"))
			return
		}
	}
	for _, k := range []string{"resource_alert_cpu", "resource_alert_mem", "resource_alert_disk"} {
		if v, ok := req[k]; ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || f < 50 || f > 100 {
				badRequest(c, fmt.Errorf("%s 应为 50–100 之间的百分比", k))
				return
			}
		}
	}
	if v, ok := req["resource_alert_minutes"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 5 || n > 120 {
			badRequest(c, errors.New("resource_alert_minutes 应为 5–120 之间的分钟数"))
			return
		}
	}
	if v, ok := req["sub_base_url"]; ok && strings.TrimSpace(v) != "" {
		u, err := url.Parse(strings.TrimSpace(v))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") {
			badRequest(c, errors.New("订阅域名格式应为 https://域名（可带端口，不带路径）"))
			return
		}
		// The subscription domain serves only subscriptions; refuse to cut
		// off the admin who is using that very host right now.
		strict := s.st.GetSetting("sub_host_strict", "1") != "0"
		if sv, ok := req["sub_host_strict"]; ok {
			strict = sv != "0"
		}
		pub, _ := url.Parse(s.cfg.PublicURL)
		host := c.Request.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if strict && strings.EqualFold(host, u.Hostname()) && (pub == nil || !strings.EqualFold(pub.Hostname(), u.Hostname())) {
			badRequest(c, errors.New("你正通过这个域名打开后台；设为订阅域名后它只开放订阅，后台会打不开。请用后台地址访问后再设置，或关闭「订阅域名只开放订阅」"))
			return
		}
	}
	if err := validUSDTSettings(req); err != nil {
		badRequest(c, err)
		return
	}
	var keys []string
	changes := map[string]string{}
	for k, v := range req {
		if !editableSettings[k] {
			continue
		}
		if secretSettings[k] {
			if v == "" {
				continue // empty means "unchanged"
			}
			v = s.st.Box.Seal(v)
		}
		if k == "sub_operators" {
			var ops []sub.Operator
			if err := json.Unmarshal([]byte(v), &ops); err != nil {
				badRequest(c, fmt.Errorf("sub_operators: %w", err))
				return
			}
			if err := sub.ValidateChain(ops); err != nil {
				badRequest(c, err)
				return
			}
		}
		if err := validateGeodataSetting(k, v); err != nil {
			badRequest(c, err)
			return
		}
		if k == "sub_update_interval" || k == "ip_ban_minutes" {
			if _, err := strconv.Atoi(v); err != nil {
				badRequest(c, fmt.Errorf("%s must be a number", k))
				return
			}
		}
		changes[k] = v
		keys = append(keys, k)
	}
	if clearBackupPass {
		changes["backup_passphrase"] = ""
		keys = append(keys, "backup_passphrase")
	}
	if err := s.st.SetSettings(changes); err != nil {
		serverError(c, err)
		return
	}
	s.auditCtx(c, "settings.update", strings.Join(keys, ","), "")
	s.auditChanges.Store(s.st.GetSetting("audit_changes", "false") == "true")
	resetSubHostCache()
	s.statusCache.Store(nil) // status page switches apply at once
	s.svcCache.Store(nil)
	for _, k := range keys {
		if geodataSettings[k] { // part of every node's spec
			var ids []string
			s.st.DB.Model(&store.Node{}).Pluck("id", &ids)
			s.MarkDirty("geodata settings", ids...)
			break
		}
	}
	_, domainsChanged := changes["unlock_service_domains"]
	if _, toggled := changes["unlock_enabled"]; toggled || domainsChanged {
		// The unlock master switch is part of backend and consumer
		// specs: re-push every node in an unlock role at once.
		var rows []store.NodeUnlock
		s.st.DB.Find(&rows)
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.NodeID)
		}
		if len(ids) > 0 {
			s.MarkDirty("unlock master switch", ids...)
		}
	}
	s.getSettings(c)
}

// --- subscription rule templates ---

func (s *Server) listSubTemplates(c *gin.Context) {
	var ts []store.SubTemplate
	s.st.DB.Order("format, name").Find(&ts)
	c.JSON(http.StatusOK, ts)
}

var errSubTemplateConflict = errors.New("模板已被其他窗口修改，请重新加载服务器内容；当前草稿已保留")

func (s *Server) updateSubTemplate(c *gin.Context) {
	var req struct {
		Content   string  `json:"content"`
		Reset     bool    `json:"reset"`
		Name      string  `json:"name"`
		IsDefault bool    `json:"isDefault"`
		Revision  *uint64 `json:"revision"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	var result store.SubTemplate
	var validationErr error
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		var current store.SubTemplate
		if err := tx.First(&current, "id = ?", c.Param("id")).Error; err != nil {
			return err
		}
		if req.Revision != nil && *req.Revision != current.Revision {
			return errSubTemplateConflict
		}
		content := req.Content
		if req.Reset {
			content = defaultTemplate(current.Format)
		} else if content == "" {
			content = current.Content
		}
		if renderer, ok := sub.Get(current.Format); ok {
			sample := []sub.Node{{Name: "sample", Server: "203.0.113.1", Port: 443, Protocol: "trojan", Password: "x"}}
			if _, err := renderer.Render(sample, sub.Info{URL: "https://example.com/sub/x"}, content); err != nil {
				validationErr = fmt.Errorf("模板无效: %w", err)
				return validationErr
			}
		}
		changes := map[string]any{"content": content, "updated_at": time.Now().UTC(), "revision": gorm.Expr("revision + 1")}
		if req.Name != "" {
			changes["name"] = req.Name
		}
		if req.IsDefault {
			changes["is_default"] = true
		}
		changed := tx.Model(&store.SubTemplate{}).Where("id = ? AND revision = ?", current.ID, current.Revision).Updates(changes)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return errSubTemplateConflict
		}
		if req.IsDefault {
			if err := tx.Model(&store.SubTemplate{}).Where("format = ? AND id <> ? AND is_default = ?", current.Format, current.ID, true).Updates(map[string]any{"is_default": false, "revision": gorm.Expr("revision + 1"), "updated_at": time.Now().UTC()}).Error; err != nil {
				return err
			}
		}
		return tx.First(&result, "id = ?", current.ID).Error
	})
	if errors.Is(err, errSubTemplateConflict) {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "template_conflict"})
		return
	}
	if err != nil {
		if validationErr != nil {
			badRequest(c, validationErr)
		} else {
			dbError(c, err)
		}
		return
	}
	s.auditCtx(c, "sub_template.update", result.Format, "")
	c.JSON(http.StatusOK, result)
}

func defaultTemplate(format string) string {
	switch format {
	case "clash":
		return sub.DefaultClashTemplate
	case "singbox":
		return sub.DefaultSingboxTemplate
	case "surge":
		return sub.DefaultSurgeTemplate
	case "loon":
		return sub.DefaultLoonTemplate
	case "quanx":
		return sub.DefaultQuanxTemplate
	}
	return ""
}

// createSubTemplate adds another named rule template for a format (starting
// from the built-in default unless content is given).
func (s *Server) createSubTemplate(c *gin.Context) {
	var req struct {
		Format  string `json:"format" binding:"required"`
		Name    string `json:"name" binding:"required"`
		Content string `json:"content"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if defaultTemplate(req.Format) == "" {
		badRequest(c, fmt.Errorf("format %s has no templates", req.Format))
		return
	}
	t := store.SubTemplate{ID: store.NewID(), Format: req.Format, Name: req.Name, Content: orDefault(req.Content, defaultTemplate(req.Format)), UpdatedAt: time.Now().UTC()}
	if r, ok := sub.Get(t.Format); ok {
		if _, err := r.Render(nil, sub.Info{}, t.Content); err != nil {
			badRequest(c, fmt.Errorf("模板无效: %w", err))
			return
		}
	}
	if err := s.st.DB.Create(&t).Error; err != nil {
		dbError(c, err)
		return
	}
	s.auditCtx(c, "sub_template.create", t.Format+"/"+t.Name, "")
	c.JSON(http.StatusCreated, t)
}

func (s *Server) deleteSubTemplate(c *gin.Context) {
	var req struct {
		Revision *uint64 `json:"revision"`
	}
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			badRequest(c, err)
			return
		}
	}
	var current store.SubTemplate
	if err := s.st.DB.First(&current, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	if req.Revision != nil && *req.Revision != current.Revision {
		c.JSON(http.StatusConflict, gin.H{"error": errSubTemplateConflict.Error(), "code": "template_conflict"})
		return
	}
	if current.IsDefault {
		c.JSON(http.StatusConflict, gin.H{"error": "默认模板不能删除，请先把其他模板设为默认"})
		return
	}
	deleted := s.st.DB.Where("id = ? AND revision = ? AND is_default = ?", current.ID, current.Revision, false).Delete(&store.SubTemplate{})
	if deleted.Error != nil {
		serverError(c, deleted.Error)
		return
	}
	if deleted.RowsAffected != 1 {
		c.JSON(http.StatusConflict, gin.H{"error": errSubTemplateConflict.Error(), "code": "template_conflict"})
		return
	}
	s.auditCtx(c, "sub_template.delete", current.Format+"/"+current.Name, "")
	c.Status(http.StatusNoContent)
}

// --- audit ---

func (s *Server) listAudit(c *gin.Context) {
	q := s.st.DB.Order("id desc")
	if v := c.Query("action"); v != "" {
		q = q.Where(s.st.Like("action LIKE ?"), v+"%")
	}
	if v := c.Query("q"); v != "" {
		like := "%" + v + "%"
		q = q.Where(s.st.Like("target LIKE ? OR detail LIKE ? OR admin LIKE ?"), like, like, like)
	}
	var total int64
	q.Model(&store.AuditLog{}).Count(&total)
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var logs []store.AuditLog
	q.Limit(limit).Offset(offset).Find(&logs)
	for i := range logs {
		if logs[i].Action == "license.server" {
			logs[i].Target, logs[i].Detail = "（已隐藏）", ""
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": logs, "total": total})
}
