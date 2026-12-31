package util

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	Version     = "0.1.0"
	ServiceName = "airu"
	DefaultPort = 8080
	DefaultHost = "0.0.0.0"
)

// Round 四舍五入到指定小数位。
func Round(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	p := math.Pow10(digits)
	return math.Round(v*p) / p
}

// Clamp 把值限制在 [min,max]。
func Clamp(v, min, max float64) float64 {
	if math.IsNaN(v) {
		return min
	}
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// FormatLocalTime 本地时间 YYYY-MM-DD HH:mm:ss.SSS。
func FormatLocalTime(ts int64) string {
	t := time.UnixMilli(ts)
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d.%03d",
		t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond()/1e6)
}

// NewTraceID 生成 8 位十六进制 traceId。
func NewTraceID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b)
}

// SafeEqual 常量时间字符串比较。
func SafeEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// PromLabelEscape Prometheus 标签值转义（双引号内）。
func PromLabelEscape(value string) string {
	s := strings.ReplaceAll(value, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

var promRegexMeta = regexp.MustCompile(`[.*+?^${}()|[\]\\]`)

// PromRegexEscape Prometheus 正则转义。
func PromRegexEscape(value string) string {
	return promRegexMeta.ReplaceAllString(value, `\$0`)
}

// NormalizeBaseURL 规范化上游/数据源基础地址，去掉末尾斜杠。
func NormalizeBaseURL(raw, label string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", fmt.Errorf("%s不能为空", label)
	}
	u, err := url.Parse(text)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%s无效：%s", label, text)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("%s仅支持 http/https：%s", label, text)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("%s不能包含查询参数或 # 片段：%s", label, text)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s不能包含用户名/密码，请使用认证配置：%s", label, text)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	out := u.String()
	out = strings.TrimRight(out, "/")
	return out, nil
}

// BuildUpstreamURL 把客户端请求路径拼到上游基础地址上（兼容 baseUrl 带 /v1）。
func BuildUpstreamURL(baseURL, reqPath, search string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	basePath := strings.TrimRight(u.Path, "/")
	p := reqPath
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if strings.HasSuffix(basePath, "/v1") && (p == "/v1" || strings.HasPrefix(p, "/v1/")) {
		basePath = basePath[:len(basePath)-3]
	}
	u.Path = basePath + p
	if u.Path == "" {
		u.Path = "/"
	}
	u.RawPath = ""
	u.RawQuery = strings.TrimPrefix(search, "?")
	u.Fragment = ""
	return u.String(), nil
}

// DeriveMetricsURL 上游直连 /metrics 地址。
func DeriveMetricsURL(baseURL, override string) (string, error) {
	custom := strings.TrimSpace(override)
	if custom != "" {
		return NormalizeBaseURL(custom, "metrics 地址")
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	basePath := strings.TrimRight(u.Path, "/")
	basePath = strings.TrimSuffix(basePath, "/v1")
	u.Path = basePath + "/metrics"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// DefaultVllmTarget 由上游 URL 推导 host:port。
func DefaultVllmTarget(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}

// BuildPromQueryURL 在基础地址后追加 /api/v1/query。
func BuildPromQueryURL(baseURL, query string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/query"
	u.RawPath = ""
	q := url.Values{}
	q.Set("query", query)
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String(), nil
}

// SplitSearch 把原始 URL 的 ? 后部分（含 ?）拆出。
func SplitSearch(rawURL string) string {
	if i := strings.Index(rawURL, "?"); i != -1 {
		return rawURL[i:]
	}
	return ""
}

// NormalizePathname 取原始 URL 的路径部分。
func NormalizePathname(rawURL string) string {
	if i := strings.Index(rawURL, "?"); i != -1 {
		return rawURL[:i]
	}
	if rawURL == "" {
		return "/"
	}
	return rawURL
}

// FormatHostForDisplay 把 0.0.0.0 / :: 转为 127.0.0.1 便于展示。
func FormatHostForDisplay(host string) string {
	if host == "0.0.0.0" || host == "::" {
		return "127.0.0.1"
	}
	return host
}

// SanitizeIP 规范化客户端 IP，非法值返回空字符串。
func SanitizeIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "::ffff:")
	if s == "::1" {
		s = "127.0.0.1"
	}
	if strings.HasPrefix(s, "[") {
		if i := strings.Index(s, "]"); i != -1 {
			rest := s[i+1:]
			if rest == "" || (strings.HasPrefix(rest, ":") && isDigits(rest[1:])) {
				s = s[1:i]
			}
		}
	}
	if ip, port, err := net.SplitHostPort(s); err == nil && isDigits(port) {
		// 仅处理裸 IPv4:port；IPv6 无方括号不会到这里成功
		if net.ParseIP(ip) != nil {
			s = ip
		}
	} else if idx := strings.LastIndex(s, ":"); idx > 0 && isDigits(s[idx+1:]) && strings.Count(s, ":") == 1 {
		if net.ParseIP(s[:idx]) != nil {
			s = s[:idx]
		}
	}
	if i := strings.Index(s, "%"); i != -1 {
		s = s[:i]
	}
	if net.ParseIP(s) == nil {
		return ""
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// GetClientIP 优先 X-Forwarded-For 第一跳，其次 X-Real-IP，最后 remote address。
func GetClientIP(remoteAddr string, headers map[string][]string) string {
	get := func(k string) string {
		for key, vals := range headers {
			if strings.EqualFold(key, k) {
				return strings.Join(vals, ",")
			}
		}
		return ""
	}
	for _, part := range strings.Split(get("X-Forwarded-For"), ",") {
		if ip := SanitizeIP(part); ip != "" {
			return ip
		}
	}
	if ip := SanitizeIP(get("X-Real-IP")); ip != "" {
		return ip
	}
	return SanitizeIP(remoteAddr)
}

// HeaderGet 不区分大小写取请求头首值（兼容 http.Header 的规范化键）。
func HeaderGet(headers map[string][]string, key string) string {
	if vals, ok := headers[key]; ok && len(vals) > 0 {
		return vals[0]
	}
	for k, vals := range headers {
		if strings.EqualFold(k, key) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

// FormatNumber 用不带指数的方式格式化数字（用于错误信息）。
func FormatNumber(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// TrimToRunes 按字符数截断。
func TrimToRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
