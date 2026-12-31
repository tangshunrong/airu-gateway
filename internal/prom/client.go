package prom

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

const MaxResponseBytes = 8 * 1024 * 1024

// DatasourceSpec 普罗数据源连接参数。
type DatasourceSpec struct {
	URL        string
	TimeoutMs  float64
	Auth       string
	Token      string
	Username   string
	Password   string
	Insecure   bool
	HostHeader string
	Hosts      map[string]string
}

// NewHTTPClient 为数据源创建带认证/Host头/hosts 映射/跳过 TLS 校验的 HTTP 客户端。
func NewHTTPClient(ds DatasourceSpec) *http.Client {
	hostMap := map[string]string{}
	for k, v := range ds.Hosts {
		key := strings.ToLower(strings.TrimSpace(k))
		ip := strings.TrimSpace(v)
		if key != "" && ip != "" {
			hostMap[key] = ip
		}
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	dialContext := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if len(hostMap) > 0 {
			if host, port, err := net.SplitHostPort(addr); err == nil {
				if mapped, ok := hostMap[strings.ToLower(host)]; ok {
					addr = net.JoinHostPort(mapped, port)
				}
			}
		}
		return dialer.DialContext(ctx, network, addr)
	}
	tlsCfg := &tls.Config{InsecureSkipVerify: ds.Insecure} //nolint:gosec // 与配置项 insecure 一致
	if ds.HostHeader != "" {
		u, err := util.NormalizeBaseURL(ds.URL, "数据源地址")
		if err == nil {
			if parsed, err2 := urlHost(u); err2 == nil && net.ParseIP(parsed) != nil {
				sni := strings.TrimSpace(ds.HostHeader)
				if h, _, err3 := net.SplitHostPort(sni); err3 == nil {
					sni = h
				}
				sni = strings.Trim(sni, "[]")
				if net.ParseIP(sni) == nil && sni != "" {
					tlsCfg.ServerName = sni
				}
			}
		}
	}
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         dialContext,
		TLSClientConfig:     tlsCfg,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	return &http.Client{Transport: tr}
}

func urlHost(raw string) (string, error) {
	// 不引入额外包；用简单的 scheme://host[:port]/... 解析
	s := strings.TrimPrefix(strings.TrimPrefix(raw, "http://"), "https://")
	if i := strings.IndexAny(s, "/?#"); i != -1 {
		s = s[:i]
	}
	if strings.HasPrefix(s, "[") {
		if i := strings.Index(s, "]"); i != -1 {
			return s[1:i], nil
		}
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return h, nil
	}
	return s, nil
}

func authHeader(ds DatasourceSpec) string {
	if ds.Auth == "bearer" && ds.Token != "" {
		return "Bearer " + ds.Token
	}
	if ds.Auth == "basic" && ds.Username != "" {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(ds.Username+":"+ds.Password))
	}
	return ""
}

type promResponse struct {
	Status    string `json:"status"`
	ErrorType string `json:"errorType"`
	Error     string `json:"error"`
	Data      struct {
		Result []struct {
			Value []any `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// QueryResult 一次即时查询的结果。
type QueryResult struct {
	Values    []float64
	RawResult int
	LatencyMs int64
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// QueryPrometheus 执行 Prometheus 即时查询（/api/v1/query）。
func QueryPrometheus(ctx context.Context, ds DatasourceSpec, query string, timeout time.Duration, client *http.Client) (*QueryResult, error) {
	targetURL, err := util.BuildPromQueryURL(ds.URL, query)
	if err != nil {
		return nil, fmt.Errorf("Prometheus 地址无效：%v", err)
	}
	timeoutMs := int(timeout / time.Millisecond)
	if timeoutMs < 200 {
		timeoutMs = 200
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, fmt.Errorf("Prometheus 请求创建失败：%v", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "airu/"+util.Version)
	if auth := authHeader(ds); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	hostHeader := strings.TrimSpace(ds.HostHeader)
	if hostHeader != "" {
		req.Host = hostHeader
	}
	if client == nil {
		client = NewHTTPClient(ds)
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("Prometheus 查询超时（%dms）", timeoutMs)
		}
		if errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("Prometheus 请求失败：请求已取消")
		}
		return nil, fmt.Errorf("Prometheus 请求失败：%v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("Prometheus 响应错误：%v", err)
	}
	if len(body) > MaxResponseBytes {
		return nil, fmt.Errorf("Prometheus 响应过大")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := collapseSpace(string(body))
		if len([]rune(snippet)) > 240 {
			snippet = string([]rune(snippet)[:240])
		}
		if snippet != "" {
			return nil, fmt.Errorf("Prometheus HTTP %d：%s", resp.StatusCode, snippet)
		}
		return nil, fmt.Errorf("Prometheus HTTP %d", resp.StatusCode)
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	var parsed promResponse
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("Prometheus 返回的不是有效 JSON")
	}
	if parsed.Status != "success" {
		msg := parsed.Error
		if msg == "" {
			msg = parsed.ErrorType
		}
		if msg == "" {
			msg = "未知错误"
		}
		return nil, fmt.Errorf("Prometheus 查询失败：%s", msg)
	}
	values := make([]float64, 0, len(parsed.Data.Result))
	for _, row := range parsed.Data.Result {
		if len(row.Value) < 2 {
			continue
		}
		var v float64
		switch x := row.Value[1].(type) {
		case string:
			f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if err != nil {
				continue
			}
			v = f
		case json.Number:
			f, err := x.Float64()
			if err != nil {
				continue
			}
			v = f
		case float64:
			v = x
		default:
			continue
		}
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			values = append(values, v)
		}
	}
	return &QueryResult{Values: values, RawResult: len(parsed.Data.Result), LatencyMs: time.Since(started).Milliseconds()}, nil
}

// TestDatasource 连通性测试：查询 vector(1)，返回 {ok, latencyMs, sample|error}（不返回 error）。
func TestDatasource(ctx context.Context, ds DatasourceSpec, timeoutMs float64) map[string]any {
	if timeoutMs <= 0 {
		timeoutMs = ds.TimeoutMs
	}
	if timeoutMs < 1000 {
		timeoutMs = 1000
	}
	if timeoutMs > 10000 {
		timeoutMs = 10000
	}
	client := NewHTTPClient(ds)
	defer client.CloseIdleConnections()
	t0 := time.Now()
	res, err := QueryPrometheus(ctx, ds, "vector(1)", time.Duration(timeoutMs)*time.Millisecond, client)
	if err != nil {
		return map[string]any{"ok": false, "latencyMs": time.Since(t0).Milliseconds(), "error": err.Error()}
	}
	var sample any
	if len(res.Values) > 0 {
		sample = res.Values[0]
	}
	return map[string]any{"ok": true, "latencyMs": time.Since(t0).Milliseconds(), "sample": sample}
}
