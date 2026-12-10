package panel

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Admin-maintained unlock data (design appendix 6): the per-service
// domain lists and the region-preference templates live in settings
// so operators can maintain them without a release. Stored values
// REPLACE the built-ins per service; absent = built-in.

// builtinRouteTemplates mirrors the original front-end defaults.
var builtinRouteTemplates = map[string][]string{
	"netflix":  {"SG", "US", "JP", "HK", "TW"},
	"disney":   {"US", "SG", "JP"},
	"youtube":  {"US", "SG", "JP", "HK"},
	"tiktok":   {"SG", "JP", "US"},
	"chatgpt":  {"US", "JP", "SG"},
	"bilibili": {"HK", "TW", "MO"},
	"hbo":      {"JP", "US", "SG", "HK"},
}

// validServiceKey reports whether key may name a custom service:
// a lower-case slug that does not collide with a built-in service.
func validServiceKey(key string) bool {
	if key == "" || len(key) > 32 || key == "custom" {
		return false
	}
	if model.UnlockServiceNames[key] != "" {
		return false // built-in keys are not custom services
	}
	for _, r := range key {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// unlockCustomServiceNames reads the admin-registered custom
// services (setting unlock_service_names: key -> display name).
func (s *Server) unlockCustomServiceNames() map[string]string {
	raw := strings.TrimSpace(s.st.GetSetting("unlock_service_names", ""))
	if raw == "" {
		return map[string]string{}
	}
	var m map[string]string
	if json.Unmarshal([]byte(raw), &m) != nil {
		return map[string]string{}
	}
	out := map[string]string{}
	for k, name := range m {
		name = strings.TrimSpace(name)
		if validServiceKey(k) && name != "" {
			out[k] = name
		}
	}
	return out
}

// unlockServiceKeys enumerates every steering service: built-ins in
// canonical order, then admin-registered custom services by key.
func (s *Server) unlockServiceKeys() []string {
	out := append([]string{}, model.UnlockServiceKeys...)
	customs := s.unlockCustomServiceNames()
	keys := make([]string, 0, len(customs))
	for k := range customs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return append(out, keys...)
}

// unlockServiceProbes reads the generic probe URLs registered for
// custom services (setting unlock_service_probes: key -> https URL).
// Only custom services use generic probes; built-ins have checkers.
func (s *Server) unlockServiceProbes() map[string]string {
	raw := strings.TrimSpace(s.st.GetSetting("unlock_service_probes", ""))
	if raw == "" {
		return map[string]string{}
	}
	var m map[string]string
	if json.Unmarshal([]byte(raw), &m) != nil {
		return map[string]string{}
	}
	names := s.unlockCustomServiceNames()
	out := map[string]string{}
	for k, u := range m {
		if _, ok := names[k]; ok && strings.HasPrefix(u, "https://") {
			out[k] = u
		}
	}
	return out
}

func (s *Server) unlockServiceName(key string) string {
	if n := model.UnlockServiceNames[key]; n != "" {
		return n
	}
	return s.unlockCustomServiceNames()[key]
}

// cleanUnlockDomains validates and normalizes a domain list:
// lower-case, trimmed, de-duplicated, sorted; every entry must be a
// plain host name suffix (labels of letters/digits/hyphens).
func cleanUnlockDomains(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, d := range in {
		d = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(d), ".")))
		if d == "" {
			continue
		}
		if strings.ContainsAny(d, "/: \\") || !strings.Contains(d, ".") {
			return nil, fmt.Errorf("域名 %q 不合法（应为如 netflix.com 的域名后缀）", d)
		}
		for _, label := range strings.Split(d, ".") {
			if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
				return nil, fmt.Errorf("域名 %q 不合法", d)
			}
			for _, r := range label {
				if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
					return nil, fmt.Errorf("域名 %q 不合法", d)
				}
			}
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Server) unlockServiceDomainOverrides() map[string][]string {
	raw := strings.TrimSpace(s.st.GetSetting("unlock_service_domains", ""))
	if raw == "" {
		return nil
	}
	var m map[string][]string
	if json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return m
}

// unlockDomainsFor resolves one service's effective domain list:
// the admin override when present, else the built-in list; the
// global extras still land on the "custom" group via the model.
func (s *Server) unlockDomainsFor(svc string, extras []string) []string {
	if ov := s.unlockServiceDomainOverrides(); ov != nil {
		if list, ok := ov[svc]; ok {
			if clean, err := cleanUnlockDomains(list); err == nil {
				return clean
			}
		}
	}
	return model.UnlockDomainsFor(svc, extras)
}

// unlockRouteTemplates resolves the effective per-service region
// preference lists (admin override per service, else built-in).
func (s *Server) unlockRouteTemplates() map[string][]string {
	out := map[string][]string{}
	for k, v := range builtinRouteTemplates {
		out[k] = append([]string{}, v...)
	}
	raw := strings.TrimSpace(s.st.GetSetting("unlock_route_templates", ""))
	if raw == "" {
		return out
	}
	var m map[string][]string
	if json.Unmarshal([]byte(raw), &m) != nil {
		return out
	}
	customs := s.unlockCustomServiceNames()
	for svc, codes := range m {
		if _, known := builtinRouteTemplates[svc]; !known {
			if _, isCustom := customs[svc]; !isCustom {
				continue
			}
		}
		var clean []string
		seen := map[string]bool{}
		for _, c := range codes {
			c = strings.ToUpper(strings.TrimSpace(c))
			if len(c) == 2 && !seen[c] {
				seen[c] = true
				clean = append(clean, c)
			}
		}
		out[svc] = clean
	}
	return out
}

// validateUnlockMaintained checks the two maintained settings at
// save time and returns the normalized JSON to store.
func validateUnlockMaintained(key, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	switch key {
	case "unlock_service_domains":
		var m map[string][]string
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return "", fmt.Errorf("服务域名配置不是合法 JSON")
		}
		out := map[string][]string{}
		for svc, list := range m {
			if svc == "custom" || (model.UnlockServiceNames[svc] == "" && !validServiceKey(svc)) {
				return "", fmt.Errorf("未知服务 %q", svc)
			}
			clean, err := cleanUnlockDomains(list)
			if err != nil {
				return "", err
			}
			out[svc] = clean
		}
		b, err := json.Marshal(out)
		return string(b), err
	case "unlock_route_templates":
		var m map[string][]string
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return "", fmt.Errorf("分流模板配置不是合法 JSON")
		}
		out := map[string][]string{}
		for svc, codes := range m {
			if _, known := builtinRouteTemplates[svc]; !known && !validServiceKey(svc) {
				return "", fmt.Errorf("未知服务 %q", svc)
			}
			var clean []string
			seen := map[string]bool{}
			for _, c := range codes {
				c = strings.ToUpper(strings.TrimSpace(c))
				if len(c) != 2 {
					return "", fmt.Errorf("地区代码 %q 不合法（两位国家/地区代码）", c)
				}
				if !seen[c] {
					seen[c] = true
					clean = append(clean, c)
				}
			}
			out[svc] = clean
		}
		b, err := json.Marshal(out)
		return string(b), err
	case "unlock_service_probes":
		var m map[string]string
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return "", fmt.Errorf("自定义平台检测地址不是合法 JSON")
		}
		out := map[string]string{}
		for k, u := range m {
			u = strings.TrimSpace(u)
			if !validServiceKey(k) {
				return "", fmt.Errorf("平台标识 %q 不合法", k)
			}
			if u == "" {
				continue
			}
			parsed, err := url.Parse(u)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" || len(u) > 300 {
				return "", fmt.Errorf("平台 %q 的检测地址不合法（需 https URL）", k)
			}
			out[k] = u
		}
		b, err := json.Marshal(out)
		return string(b), err
	case "unlock_service_names":
		var m map[string]string
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return "", fmt.Errorf("自定义平台配置不是合法 JSON")
		}
		out := map[string]string{}
		for k, name := range m {
			name = strings.TrimSpace(name)
			if !validServiceKey(k) {
				return "", fmt.Errorf("平台标识 %q 不合法（小写字母/数字/-/_，且不能与内置平台重名）", k)
			}
			if name == "" || len(name) > 40 {
				return "", fmt.Errorf("平台 %q 的名称不合法", k)
			}
			out[k] = name
		}
		b, err := json.Marshal(out)
		return string(b), err
	}
	return raw, nil
}
