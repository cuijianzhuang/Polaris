package panel

import (
	"encoding/json"
	"fmt"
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
	for svc, codes := range m {
		if _, known := builtinRouteTemplates[svc]; !known {
			continue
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
			if model.UnlockServiceNames[svc] == "" || svc == "custom" {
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
			if _, known := builtinRouteTemplates[svc]; !known {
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
	}
	return raw, nil
}
