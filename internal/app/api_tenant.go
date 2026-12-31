package app

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func tenantNonNeg(v any) (float64, bool) {
	var f float64
	var ok bool
	switch nv := v.(type) {
	case float64:
		f, ok = nv, true
	case json.Number:
		parsed, err := nv.Float64()
		if err != nil {
			return 0, false
		}
		f, ok = parsed, true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(nv), 64)
		if err != nil {
			return 0, false
		}
		f, ok = parsed, true
	}
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f, true
}

func configMarshalMap(cfg *config.Config) (map[string]any, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func tenantViewMap(cfg *config.Config, org string) map[string]any {
	// Deep copy via JSON to avoid mutating live config, then redact secrets in tenant-owned upstreams.
	full, err := configMarshalMap(cfg)
	if err != nil {
		return map[string]any{"org": org}
	}
	redacted := buildConfigForRole(cfg, RoleViewer)
	_ = full
	getArray := func(src map[string]any, key string) []any {
		arr, _ := src[key].([]any)
		return arr
	}
	models := []any{}
	for _, it := range getArray(redacted, "models") {
		if m, ok := it.(map[string]any); ok {
			if o, _ := m["org"].(string); o == org {
				models = append(models, m)
			}
		}
	}
	upstreams := []any{}
	for _, it := range getArray(redacted, "upstreams") {
		if m, ok := it.(map[string]any); ok {
			if o, _ := m["org"].(string); o == org {
				// Redact all header/query values from tenant view as well.
				if hm, ok := m["headers"].(map[string]any); ok {
					for k := range hm {
						hm[k] = ""
					}
				}
				upstreams = append(upstreams, m)
			}
		}
	}
	teams := []any{}
	for _, it := range getArray(redacted, "teams") {
		if m, ok := it.(map[string]any); ok {
			if o, _ := m["org"].(string); o == org {
				teams = append(teams, m)
			}
		}
	}
	orgInfo := map[string]any{"name": org}
	if oc := findOrgConfig(cfg, org); oc != nil {
		orgInfo["dailyBudgetUsd"] = oc.DailyBudgetUsd
		orgInfo["monthlyBudgetUsd"] = oc.MonthlyBudgetUsd
		orgInfo["rateLimit"] = oc.RateLimit
	}
	return map[string]any{
		"org": org, "models": models, "upstreams": upstreams, "teams": teams,
		"organization": orgInfo, "rateLimit": orgInfo["rateLimit"],
		"currency": func() string {
			if cfg != nil {
				return cfg.Billing.Currency
			}
			return "USD"
		}(),
	}
}

// handleTenantAPI provides tenant-scoped model/upstream/rate-limit management for org-bound identities.
func (g *Gateway) handleTenantAPI(w http.ResponseWriter, r *http.Request, pathname, method string, identity AuthIdentity) bool {
	if pathname != "/api/tenant/config" {
		return false
	}
	org := strings.TrimSpace(identity.Org)
	if org == "" {
		sendAPIError(w, http.StatusForbidden, "租户配置接口需要绑定组织的账号（org_admin 或具备 org 的用户）")
		return true
	}
	if method == http.MethodGet {
		if !identityHasPerm(identity, PermConfigRead) && !identityHasPerm(identity, PermTenant) && !identityHasPerm(identity, PermKeys) {
			sendAPIError(w, http.StatusForbidden, "权限不足")
			return true
		}
		cfg := g.Config()
		if cfg == nil || findOrgConfig(cfg, org) == nil {
			sendAPIError(w, http.StatusNotFound, "组织不存在："+org)
			return true
		}
		sendJSON(w, 200, map[string]any{"ok": true, "config": tenantViewMap(cfg, org), "org": org})
		return true
	}
	if method != http.MethodPut && method != http.MethodPost {
		sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return true
	}
	if !identityHasPerm(identity, PermTenant) && !identityHasPerm(identity, PermConfigWrite) {
		sendAPIError(w, http.StatusForbidden, "需要租户管理权限（tenant:manage）")
		return true
	}
	body, err := readJSONBody(r, 2*1024*1024)
	if err != nil {
		he, _ := err.(*apiHTTPError)
		status := 400
		if he != nil {
			status = he.status
		}
		sendAPIError(w, status, "请求体无效")
		return true
	}
	m, _ := body.(map[string]any)
	if m == nil {
		sendAPIError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return true
	}
	if wrapped, ok := m["config"].(map[string]any); ok {
		m = wrapped
	}
	cfg := g.Config()
	if cfg == nil || findOrgConfig(cfg, org) == nil {
		sendAPIError(w, http.StatusNotFound, "组织不存在："+org)
		return true
	}
	rawMap, err := configMarshalMap(cfg)
	if err != nil {
		sendAPIError(w, http.StatusInternalServerError, "读取当前配置失败："+err.Error())
		return true
	}
	existingUps := map[string]*config.Upstream{}
	for i := range cfg.Upstreams {
		existingUps[cfg.Upstreams[i].ID] = &cfg.Upstreams[i]
	}
	// Filter existing raw arrays to keep non-org entries.
	keepNonOrg := func(key string) []any {
		out := []any{}
		if arr, ok := rawMap[key].([]any); ok {
			for _, it := range arr {
				if mm, ok := it.(map[string]any); ok {
					if o, _ := mm["org"].(string); o != "" && o == org {
						continue
					}
				}
				out = append(out, it)
			}
		}
		return out
	}
	if rawUps, exists := m["upstreams"]; exists {
		arr, ok := rawUps.([]any)
		if !ok {
			sendAPIError(w, http.StatusBadRequest, "upstreams 必须是数组")
			return true
		}
		cleaned := keepNonOrg("upstreams")
		for i, item := range arr {
			um, ok := item.(map[string]any)
			if !ok {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("upstreams[%d] 必须是对象", i))
				return true
			}
			id := strings.TrimSpace(mapStr(um, "id"))
			if id == "" {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("upstreams[%d] 缺少 id", i))
				return true
			}
			if ex := existingUps[id]; ex != nil && ex.Org != org {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("服务实例 ID %s 已被全局或其他组织占用，不能修改", id))
				return true
			}
			cp := map[string]any{}
			for k, v := range um {
				cp[k] = v
			}
			cp["org"] = org
			if ex := existingUps[id]; ex != nil && ex.Org == org {
				// Preserve credentials when tenant submits redacted/empty values.
				if s, _ := cp["apiKey"].(string); strings.TrimSpace(s) == "" && ex.APIKey != "" {
					cp["apiKey"] = ex.APIKey
				}
				mergeHeaderSecrets(cp, "headers", ex.Headers)
				mergeHeaderSecrets(cp, "query", ex.Query)
				if om, ok := cp["oauth"].(map[string]any); ok {
					if s, _ := om["clientSecret"].(string); s == "" && ex.OAuth != nil {
						om["clientSecret"] = ex.OAuth.ClientSecret
					}
					if ex.OAuth != nil && len(ex.OAuth.ExtraParams) > 0 {
						mergeHeaderSecrets(om, "extraParams", ex.OAuth.ExtraParams)
					}
				}
				if am, ok := cp["awsSigV4"].(map[string]any); ok && ex.AWSSigV4 != nil {
					if s, _ := am["secretKey"].(string); s == "" {
						am["secretKey"] = ex.AWSSigV4.SecretKey
					}
					if s, _ := am["accessKey"].(string); s == "" {
						am["accessKey"] = ex.AWSSigV4.AccessKey
					}
					if s, _ := am["sessionToken"].(string); s == "" {
						am["sessionToken"] = ex.AWSSigV4.SessionToken
					}
				}
			}
			cleaned = append(cleaned, cp)
		}
		rawMap["upstreams"] = cleaned
	}
	if rawModels, exists := m["models"]; exists {
		arr, ok := rawModels.([]any)
		if !ok {
			sendAPIError(w, http.StatusBadRequest, "models 必须是数组")
			return true
		}
		usedNames := map[string]bool{}
		usedAliases := map[string]bool{}
		for i := range cfg.Models {
			if cfg.Models[i].Org == org {
				continue
			}
			usedNames[cfg.Models[i].Name] = true
			for _, a := range cfg.Models[i].Aliases {
				usedAliases[a] = true
			}
		}
		cleaned := keepNonOrg("models")
		for i, item := range arr {
			mm, ok := item.(map[string]any)
			if !ok {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("models[%d] 必须是对象", i))
				return true
			}
			name := strings.TrimSpace(mapStr(mm, "name"))
			if name == "" {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("models[%d] 缺少 name", i))
				return true
			}
			if usedNames[name] || usedAliases[name] {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("模型名 %s 与全局或其他组织模型冲突", name))
				return true
			}
			cp := map[string]any{}
			for k, v := range mm {
				cp[k] = v
			}
			cp["org"] = org
			if aliases, ok := cp["aliases"].([]any); ok {
				for _, a := range aliases {
					if as, ok := a.(string); ok {
						if usedNames[strings.TrimSpace(as)] || usedAliases[strings.TrimSpace(as)] {
							sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("模型别名 %s 与全局或其他组织模型冲突", as))
							return true
						}
					}
				}
			}
			cleaned = append(cleaned, cp)
		}
		rawMap["models"] = cleaned
	}
	if rawTeams, exists := m["teams"]; exists {
		arr, ok := rawTeams.([]any)
		if !ok {
			sendAPIError(w, http.StatusBadRequest, "teams 必须是数组")
			return true
		}
		cleaned := keepNonOrg("teams")
		usedNames := map[string]bool{}
		for _, it := range cleaned {
			if tm, ok := it.(map[string]any); ok {
				if name := strings.TrimSpace(mapStr(tm, "name")); name != "" {
					usedNames[name] = true
				}
			}
		}
		for i, item := range arr {
			tm, ok := item.(map[string]any)
			if !ok {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("teams[%d] 必须是对象", i))
				return true
			}
			name := strings.TrimSpace(mapStr(tm, "name"))
			if name == "" {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("teams[%d] 缺少 name", i))
				return true
			}
			if usedNames[name] {
				sendAPIError(w, http.StatusBadRequest, fmt.Sprintf("团队名称 %s 与全局或其他组织团队冲突", name))
				return true
			}
			usedNames[name] = true
			cp := map[string]any{}
			for k, v := range tm {
				cp[k] = v
			}
			cp["org"] = org
			for _, key := range []string{"dailyBudgetUsd", "monthlyBudgetUsd"} {
				if v, exists := cp[key]; exists && v != nil {
					f, ok := tenantNonNeg(v)
					if !ok {
						sendAPIError(w, http.StatusBadRequest, "团队预算必须是非负数字")
						return true
					}
					cp[key] = f
				}
			}
			cleaned = append(cleaned, cp)
		}
		rawMap["teams"] = cleaned
	}
	// Organization-level budgets and rate limits: accept either a nested
	// "organization" object (dailyBudgetUsd/monthlyBudgetUsd/rateLimit) or the
	// legacy top-level "rateLimit" field.
	var orgPatch map[string]any
	if om, ok := m["organization"].(map[string]any); ok {
		orgPatch = om
	}
	rawRL, hasRL := m["rateLimit"]
	orgs, _ := rawMap["organizations"].([]any)
	applyOrgPatch := hasRL || orgPatch != nil || m["dailyBudgetUsd"] != nil || m["monthlyBudgetUsd"] != nil
	if applyOrgPatch {
		found := false
		for _, it := range orgs {
			om, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if name, _ := om["name"].(string); name == org {
				parseNonNeg := func(key string, v any) (float64, bool) {
					if v == nil {
						return 0, false
					}
					return tenantNonNeg(v)
				}
				badBudget := false
				if orgPatch != nil {
					for _, key := range []string{"dailyBudgetUsd", "monthlyBudgetUsd"} {
						if v, exists := orgPatch[key]; exists && v != nil {
							f, ok := parseNonNeg(key, v)
							if !ok {
								badBudget = true
								break
							}
							om[key] = f
						}
					}
					if rl, exists := orgPatch["rateLimit"]; exists && rl != nil {
						om["rateLimit"] = rl
					}
				}
				for _, key := range []string{"dailyBudgetUsd", "monthlyBudgetUsd"} {
					if v, exists := m[key]; exists && v != nil {
						f, ok := parseNonNeg(key, v)
						if !ok {
							badBudget = true
							break
						}
						om[key] = f
					}
				}
				if hasRL {
					om["rateLimit"] = rawRL
				}
				if badBudget {
					sendAPIError(w, http.StatusBadRequest, "组织预算必须是非负数字")
					return true
				}
				found = true
				break
			}
		}
		if !found {
			sendAPIError(w, http.StatusBadRequest, "配置中未找到组织记录")
			return true
		}
		rawMap["organizations"] = orgs
	}
	updated, uerr := g.UpdateConfig(rawMap)
	if uerr != nil {
		auditEvent(g, r, identity.Username, identity.Role, "tenant_config_update", org, uerr.Error(), false)
		if ce, ok := uerr.(*config.ConfigError); ok {
			sendJSON(w, 400, map[string]any{"ok": false, "error": ce.Error(), "errors": ce.Errors})
		} else {
			sendAPIError(w, http.StatusBadRequest, "保存租户配置失败："+uerr.Error())
		}
		return true
	}
	auditEvent(g, r, identity.Username, identity.Role, "tenant_config_update", org, fmt.Sprintf("revision=%d", g.Revision()), true)
	g.broadcastClusterStateMaybe()
	sendJSON(w, 200, map[string]any{"ok": true, "config": tenantViewMap(updated, org), "org": org, "message": "租户配置已保存并热生效"})
	return true
}

func mergeHeaderSecrets(cp map[string]any, key string, existing map[string]string) {
	if len(existing) == 0 {
		return
	}
	hm, ok := cp[key].(map[string]any)
	if !ok {
		return
	}
	for k, v := range hm {
		if s, ok := v.(string); ok && s == "" {
			if oldVal, exists := existing[k]; exists {
				hm[k] = oldVal
			}
		}
	}
}
