package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// ModerationClient calls an external content-safety provider (OpenAI-compatible /moderations or simple JSON).
type ModerationClient struct {
	cfg    config.ModerationConfig
	client *http.Client
}

func NewModerationClient(cfg config.ModerationConfig) *ModerationClient {
	if !cfg.Enabled || strings.TrimSpace(cfg.URL) == "" {
		return nil
	}
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &ModerationClient{cfg: cfg, client: &http.Client{Timeout: timeout}}
}

func (m *ModerationClient) Config() config.ModerationConfig {
	if m == nil {
		return config.ModerationConfig{}
	}
	return m.cfg
}

// Check sends text to the moderation provider; returns flagged status and category names.
func (m *ModerationClient) Check(ctx context.Context, text string) (bool, []string, error) {
	if m == nil {
		return false, nil, nil
	}
	if len(text) > 128*1024 {
		text = text[:128*1024]
	}
	payload := map[string]any{"input": text}
	if m.cfg.Model != "" {
		payload["model"] = m.cfg.Model
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return false, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if m.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.cfg.APIKey)
	}
	for k, v := range m.cfg.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return false, nil, fmt.Errorf("审核服务请求失败：%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return false, nil, fmt.Errorf("审核服务返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var out struct {
		Flagged    bool     `json:"flagged"`
		Categories []string `json:"categories"`
		Reason     string   `json:"reason"`
		Results    []struct {
			Flagged    bool           `json:"flagged"`
			Categories map[string]any `json:"categories"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return false, nil, fmt.Errorf("审核服务响应无效：%v", err)
	}
	flagged := out.Flagged
	cats := append([]string(nil), out.Categories...)
	for _, r := range out.Results {
		if r.Flagged {
			flagged = true
		}
		for name, val := range r.Categories {
			switch v := val.(type) {
			case bool:
				if v {
					cats = append(cats, name)
				}
			case float64:
				if v >= 0.5 {
					cats = append(cats, name)
				}
			}
		}
	}
	if out.Reason != "" {
		cats = append(cats, out.Reason)
	}
	if flagged && len(cats) == 0 {
		cats = []string{"flagged"}
	}
	return flagged, cats, nil
}

// gatewayModeration returns the configured moderation client (nil when disabled).
func (g *Gateway) gatewayModeration() *ModerationClient {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.moderation
}

var errModerationUnavailable = errors.New("moderation unavailable")
