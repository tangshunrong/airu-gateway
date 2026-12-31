package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

type oauthTokenEntry struct {
	token     string
	expiresAt time.Time
}

func oauthCacheKey(up *config.Upstream) string {
	if up.OAuth == nil {
		return up.ID
	}
	return up.ID + "|" + up.OAuth.TokenURL + "|" + up.OAuth.ClientID + "|" + up.OAuth.Scope + "|" + up.OAuth.Audience
}

// upstreamOAuthToken returns a cached client_credentials access token, fetching a new one when needed.
func (g *Gateway) upstreamOAuthToken(ctx context.Context, up *config.Upstream) (string, error) {
	if up == nil || up.OAuth == nil || !up.OAuth.Enabled {
		return "", nil
	}
	oc := up.OAuth
	skew := time.Duration(oc.ExpirySkewSec) * time.Second
	if skew <= 0 {
		skew = 60 * time.Second
	}
	key := oauthCacheKey(up)
	now := time.Now()
	g.oauthMu.Lock()
	defer g.oauthMu.Unlock()
	if entry := g.oauthTokens[key]; entry != nil && entry.token != "" && now.Add(skew).Before(entry.expiresAt) {
		return entry.token, nil
	}
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	if strings.TrimSpace(oc.Scope) != "" {
		form.Set("scope", strings.TrimSpace(oc.Scope))
	}
	if strings.TrimSpace(oc.Audience) != "" {
		form.Set("audience", strings.TrimSpace(oc.Audience))
	}
	for k, v := range oc.ExtraParams {
		if strings.TrimSpace(k) != "" {
			form.Set(strings.TrimSpace(k), v)
		}
	}
	if oc.ClientSecret == "" {
		form.Set("client_id", oc.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oc.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("构造 OAuth 令牌请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if oc.ClientSecret != "" {
		req.SetBasicAuth(oc.ClientID, oc.ClientSecret)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("OAuth 令牌请求失败：%v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return "", fmt.Errorf("OAuth 令牌端点返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var payload struct {
		AccessToken string  `json:"access_token"`
		TokenType   string  `json:"token_type"`
		ExpiresIn   float64 `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || strings.TrimSpace(payload.AccessToken) == "" {
		return "", fmt.Errorf("OAuth 令牌响应无效（缺少 access_token）")
	}
	expiresIn := payload.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	g.oauthTokens[key] = &oauthTokenEntry{token: payload.AccessToken, expiresAt: now.Add(time.Duration(expiresIn * float64(time.Second)))}
	return payload.AccessToken, nil
}

func (g *Gateway) clearOAuthToken(id string) {
	if g == nil {
		return
	}
	g.oauthMu.Lock()
	for k := range g.oauthTokens {
		if k == id || strings.HasPrefix(k, id+"|") {
			delete(g.oauthTokens, k)
		}
	}
	g.oauthMu.Unlock()
}
