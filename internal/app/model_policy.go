package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// resolveFallbackChain returns the primary route followed by enabled fallback routes (deduplicated, cycle-safe).
func resolveFallbackChain(cfg *config.Config, primary *config.ModelRoute) []*config.ModelRoute {
	if primary == nil {
		return nil
	}
	chain := []*config.ModelRoute{primary}
	if cfg == nil || len(primary.FallbackModels) == 0 {
		return chain
	}
	seen := map[string]bool{primary.Name: true}
	var walk func(route *config.ModelRoute, depth int)
	walk = func(route *config.ModelRoute, depth int) {
		if depth > 16 {
			return
		}
		for _, fbName := range route.FallbackModels {
			if seen[fbName] || len(chain) >= 16 {
				continue
			}
			fb := resolveModelRoute(cfg, fbName)
			if fb == nil || !fb.Enabled || seen[fb.Name] {
				continue
			}
			seen[fb.Name] = true
			chain = append(chain, fb)
			walk(fb, depth+1)
		}
	}
	walk(primary, 0)
	return chain
}

// selectRouteUpstreams applies the first matching route rule (header / gateway API key attributes) and returns
// the candidate upstream IDs; falls back to route.Upstreams when no rule matches.
func selectRouteUpstreams(route *config.ModelRoute, r *http.Request, keyRec APIKeyRecord, hasKey bool) []string {
	if route == nil {
		return nil
	}
	for _, rule := range route.RouteRules {
		matched := true
		if rule.Header != "" {
			hv := ""
			if r != nil {
				hv = strings.TrimSpace(getHeaderCaseInsensitive(r.Header, rule.Header))
			}
			if rule.Value == "" || rule.Value == "*" {
				if hv == "" {
					matched = false
				}
			} else if hv != rule.Value {
				matched = false
			}
		}
		if matched && rule.APIKeyName != "" {
			if !hasKey || keyRec.Name != rule.APIKeyName {
				matched = false
			}
		}
		if matched && rule.APIKeyID != "" {
			if !hasKey || keyRec.ID != rule.APIKeyID {
				matched = false
			}
		}
		if matched && rule.Team != "" {
			if !hasKey || keyRec.Team != rule.Team {
				matched = false
			}
		}
		if matched {
			return append([]string(nil), rule.Upstreams...)
		}
	}
	return append([]string(nil), route.Upstreams...)
}

// routeUpstreamModelName resolves the model name sent to a specific upstream:
// route.UpstreamModels[upstreamID] > route.UpstreamModel > route.Name.
func routeUpstreamModelName(route *config.ModelRoute, upstreamID string) string {
	if route == nil {
		return ""
	}
	if upstreamID != "" {
		if v := strings.TrimSpace(route.UpstreamModels[upstreamID]); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(route.UpstreamModel); v != "" {
		return v
	}
	return route.Name
}

// buildRouteBody applies model request policy (removeParams/defaultParams/overrideParams) and rewrites the
// upstream model name for the selected upstream. It re-analyzes the body when changed so token/max_tokens
// estimates stay accurate.
func buildRouteBody(rawBody []byte, info AnalyzeResult, route *config.ModelRoute, upstreamID string) ([]byte, AnalyzeResult, bool) {
	if route == nil || info.JSONMap == nil {
		return rawBody, info, false
	}
	targetModel := routeUpstreamModelName(route, upstreamID)
	changed := false
	clone := make(map[string]any, len(info.JSONMap)+len(route.DefaultParams)+len(route.OverrideParams))
	for k, v := range info.JSONMap {
		clone[k] = v
	}
	for _, k := range route.RemoveParams {
		if _, exists := clone[k]; exists {
			delete(clone, k)
			changed = true
		}
	}
	for k, v := range route.DefaultParams {
		if _, exists := clone[k]; !exists {
			clone[k] = v
			changed = true
		}
	}
	for k, v := range route.OverrideParams {
		clone[k] = v
		changed = true
	}
	if cur, _ := clone["model"].(string); cur != targetModel {
		clone["model"] = targetModel
		changed = true
	}
	if !changed {
		return rawBody, info, false
	}
	b, err := json.Marshal(clone)
	if err != nil {
		return rawBody, info, false
	}
	return b, analyzeRequest(b), true
}

// resolveKeyOrg resolves the effective organization for an API key / inference JWT identity:
// explicit key org first, then the org of its team. Used consistently by routing, org limits,
// billing ledger attribution, model visibility and sticky canary.
func resolveKeyOrg(cfg *config.Config, rec APIKeyRecord) string {
	if o := strings.TrimSpace(rec.Org); o != "" {
		return o
	}
	if rec.Team != "" && cfg != nil {
		for _, tm := range cfg.Teams {
			if tm.Name == rec.Team {
				return strings.TrimSpace(tm.Org)
			}
		}
	}
	return ""
}

// canaryStickyValue resolves the hash key for sticky canary routing by user/tenant/request.
func canaryStickyValue(route *config.ModelRoute, r *http.Request, keyRec APIKeyRecord, hasKey bool, clientIP, traceID string) string {
	if route == nil {
		return traceID
	}
	sticky := strings.ToLower(strings.TrimSpace(route.Canary.StickyBy))
	if sticky == "" {
		sticky = "user"
	}
	userKey := ""
	if hasKey {
		if keyRec.ID != "" {
			userKey = "user:" + keyRec.ID
		} else if keyRec.Name != "" {
			userKey = "username:" + keyRec.Name
		}
	}
	if userKey == "" && r != nil {
		if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
			sum := sha256.Sum256([]byte(auth))
			userKey = "auth:" + hex.EncodeToString(sum[:8])
		} else if xk := strings.TrimSpace(r.Header.Get("x-api-key")); xk != "" {
			sum := sha256.Sum256([]byte(xk))
			userKey = "xkey:" + hex.EncodeToString(sum[:8])
		}
	}
	switch sticky {
	case "request":
		return traceID
	case "header":
		if r != nil && route.Canary.Header != "" {
			if hv := strings.TrimSpace(getHeaderCaseInsensitive(r.Header, route.Canary.Header)); hv != "" {
				return "header:" + route.Canary.Header + "=" + hv
			}
		}
	case "api_key":
		if userKey != "" {
			return userKey
		}
	case "team":
		if hasKey && strings.TrimSpace(keyRec.Team) != "" {
			return "team:" + strings.TrimSpace(keyRec.Team)
		}
	case "org":
		if hasKey && strings.TrimSpace(keyRec.Org) != "" {
			return "org:" + strings.TrimSpace(keyRec.Org)
		}
	case "client_ip":
		return "ip:" + clientIP
	}
	// Default "user": API key identity, then client IP as a stable fallback.
	if userKey != "" {
		return userKey
	}
	if clientIP != "" {
		return "ip:" + clientIP
	}
	return traceID
}

// applyCanaryRoute splits candidate upstreams by percentage: deterministic FNV bucket of traceID.
// Kept for unit tests; proxy uses applyCanaryRouteKey with a sticky identity key.
func applyCanaryRoute(route *config.ModelRoute, upstreams []string, traceID string) []string {
	return applyCanaryRouteKey(route, upstreams, traceID)
}

func applyCanaryRouteKey(route *config.ModelRoute, upstreams []string, stickyKey string) []string {
	if route == nil || !route.Canary.Enabled || len(route.Canary.Upstreams) == 0 || len(upstreams) == 0 {
		return upstreams
	}
	percent := route.Canary.Percent
	if percent <= 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	canarySet := map[string]bool{}
	for _, id := range route.Canary.Upstreams {
		canarySet[id] = true
	}
	// FNV-1a 32-bit hash.
	var h uint32 = 2166136261
	for i := 0; i < len(stickyKey); i++ {
		h ^= uint32(stickyKey[i])
		h *= 16777619
	}
	bucket := float64(h%10000) / 100.0
	wantCanary := bucket < percent
	out := make([]string, 0, len(upstreams))
	for _, id := range upstreams {
		isCanary := canarySet[id]
		if isCanary == wantCanary {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return upstreams
	}
	return out
}

// selectCostRoutingUpstreams routes simple prompts to cheaper upstreams and complex prompts to premium ones.
// Complexity is determined by prompt token estimate, image presence, tool definitions and configured keywords.
func selectCostRoutingUpstreams(route *config.ModelRoute, upstreams []string, info AnalyzeResult) []string {
	if route == nil || !route.CostRouting.Enabled || len(route.Upstreams) < 2 {
		return upstreams
	}
	cr := route.CostRouting
	complex := info.PromptTokens > int(cr.SimpleMaxPromptTokens) || info.Images > 0
	if !complex && info.JSONMap != nil {
		if tools, ok := info.JSONMap["tools"].([]any); ok && len(tools) > 0 {
			complex = true
		}
	}
	if !complex && len(cr.ComplexKeywords) > 0 && info.JSONMap != nil {
		text := strings.ToLower(extractGuardrailText(info.JSONMap))
		for _, kw := range cr.ComplexKeywords {
			if k := strings.ToLower(strings.TrimSpace(kw)); k != "" && strings.Contains(text, k) {
				complex = true
				break
			}
		}
	}
	var chosen map[string]bool
	if complex {
		if len(cr.ComplexUpstreams) > 0 {
			chosen = map[string]bool{}
			for _, id := range cr.ComplexUpstreams {
				chosen[id] = true
			}
		} else if len(cr.SimpleUpstreams) > 0 {
			simple := map[string]bool{}
			for _, id := range cr.SimpleUpstreams {
				simple[id] = true
			}
			chosen = map[string]bool{}
			for _, id := range route.Upstreams {
				if !simple[id] {
					chosen[id] = true
				}
			}
		}
	} else if len(cr.SimpleUpstreams) > 0 {
		chosen = map[string]bool{}
		for _, id := range cr.SimpleUpstreams {
			chosen[id] = true
		}
	}
	if len(chosen) == 0 {
		return upstreams
	}
	out := make([]string, 0, len(upstreams))
	for _, id := range upstreams {
		if chosen[id] {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return upstreams
	}
	return out
}

// regionTierIndex returns the failover tier index for an upstream region; unlisted/empty regions go last.
func regionTierIndex(regions []string, region string) int {
	if len(regions) == 0 {
		return 0
	}
	for i, rg := range regions {
		if rg == region {
			return i
		}
	}
	return len(regions)
}
