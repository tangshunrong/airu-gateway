package app

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

type spanAttr struct {
	Key   string
	Value any
}

// Span is a minimal OpenTelemetry-compatible server span.
type Span struct {
	tracer       *Tracer
	TraceID      string
	SpanID       string
	ParentSpanID string
	Name         string
	Start        time.Time
	mu           sync.Mutex
	attrs        []spanAttr
	statusCode   int
	statusMsg    string
	ended        bool
}

func (s *Span) SetAttribute(key string, value any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.attrs = append(s.attrs, spanAttr{Key: key, Value: value})
	s.mu.Unlock()
}

func (s *Span) SetStatus(code int, msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.statusCode = code
	s.statusMsg = msg
	s.mu.Unlock()
}

func (s *Span) Traceparent() string {
	if s == nil {
		return ""
	}
	return "00-" + s.TraceID + "-" + s.SpanID + "-01"
}

func (s *Span) End() {
	if s == nil || s.tracer == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	attrs := append([]spanAttr(nil), s.attrs...)
	statusCode, statusMsg := s.statusCode, s.statusMsg
	s.mu.Unlock()
	s.tracer.exportSpan(&otlpSpan{
		TraceID: s.TraceID, SpanID: s.SpanID, ParentSpanID: s.ParentSpanID, Name: s.Name,
		Start: s.Start, End: time.Now(), Attrs: attrs, StatusCode: statusCode, StatusMsg: statusMsg,
	})
}

type otlpSpan struct {
	TraceID      string
	SpanID       string
	ParentSpanID string
	Name         string
	Start        time.Time
	End          time.Time
	Attrs        []spanAttr
	StatusCode   int
	StatusMsg    string
}

// Tracer generates W3C trace contexts, propagates traceparent upstream and exports OTLP/HTTP JSON spans.
// It supports custom headers, TLS (custom CA / insecure), bounded queueing, batching and retry.
type Tracer struct {
	mu      sync.RWMutex
	cfg     config.TracingConfig
	enabled bool
	client  *http.Client
	queue   chan *otlpSpan
	stopCh  chan struct{}
	wg      sync.WaitGroup
	started bool
	dropped uint64
	sent    uint64
	failed  uint64
}

func NewTracer() *Tracer {
	return &Tracer{stopCh: make(chan struct{})}
}

func buildTraceHTTPClient(cfg config.TracingConfig) *http.Client {
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.Insecure {
		tlsCfg.InsecureSkipVerify = true
	}
	if strings.TrimSpace(cfg.TLSCAFile) != "" {
		if pem, err := os.ReadFile(cfg.TLSCAFile); err == nil {
			pool := x509.NewCertPool()
			if pool.AppendCertsFromPEM(pem) {
				tlsCfg.RootCAs = pool
			}
		}
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: tlsCfg, ForceAttemptHTTP2: true}
	return &http.Client{Timeout: timeout, Transport: tr}
}

func (t *Tracer) Configure(cfg config.TracingConfig) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.cfg = cfg
	t.enabled = cfg.Enabled && strings.TrimSpace(cfg.OTLPEndpoint) != "" && cfg.SampleRate > 0
	if old := t.client; old != nil {
		if tr, ok := old.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}
	t.client = buildTraceHTTPClient(cfg)
	if t.enabled && !t.started {
		t.started = true
		qsize := int(cfg.MaxQueueSize)
		if qsize < 1 {
			qsize = 512
		}
		t.queue = make(chan *otlpSpan, qsize)
		t.wg.Add(1)
		go t.exportLoop()
	}
	t.mu.Unlock()
}

func (t *Tracer) IsEnabled() bool {
	if t == nil {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.enabled
}

// DroppedSpans returns the number of spans dropped because the export queue was full.
func (t *Tracer) DroppedSpans() uint64 {
	if t == nil {
		return 0
	}
	return atomic.LoadUint64(&t.dropped)
}

func parseTraceparent(v string) (traceID, parentSpanID string, ok bool) {
	parts := strings.Split(strings.TrimSpace(v), "-")
	if len(parts) < 4 || len(parts[0]) != 2 || parts[0] == "ff" || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return "", "", false
	}
	if parts[1] == "00000000000000000000000000000000" || parts[2] == "0000000000000000" {
		return "", "", false
	}
	for _, s := range []string{parts[0], parts[1], parts[2], parts[3]} {
		if _, err := hex.DecodeString(s); err != nil {
			return "", "", false
		}
	}
	return strings.ToLower(parts[1]), strings.ToLower(parts[2]), true
}

func randomHexBytes(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(b)
}

// StartSpan starts a server span for r (or returns nil when tracing is disabled/sampled out).
func (t *Tracer) StartSpan(r *http.Request, name string) *Span {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	cfg := t.cfg
	enabled := t.enabled
	t.mu.RUnlock()
	if !enabled || r == nil || !strings.HasPrefix(r.URL.Path, "/v1") {
		// Tracing currently instruments inference endpoints to keep cardinality bounded.
		return nil
	}
	if cfg.SampleRate < 1 {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		n := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		if float64(n)/float64(1<<32) >= cfg.SampleRate {
			return nil
		}
	}
	traceID, parentID, _ := parseTraceparent(r.Header.Get("traceparent"))
	if traceID == "" {
		traceID = randomHexBytes(16)
	}
	span := &Span{
		tracer: t, TraceID: traceID, SpanID: randomHexBytes(8), ParentSpanID: parentID,
		Name: name, Start: time.Now(),
	}
	r.Header.Set("traceparent", span.Traceparent())
	return span
}

func (t *Tracer) exportSpan(s *otlpSpan) {
	if t == nil || s == nil {
		return
	}
	t.mu.RLock()
	q := t.queue
	enabled := t.enabled
	t.mu.RUnlock()
	if !enabled || q == nil {
		return
	}
	select {
	case q <- s:
	default: // drop when exporter is overloaded; never block request path
		atomic.AddUint64(&t.dropped, 1)
	}
}

func (t *Tracer) batchSize() int {
	t.mu.RLock()
	n := int(t.cfg.BatchSize)
	t.mu.RUnlock()
	if n < 1 {
		n = 128
	}
	return n
}

func (t *Tracer) flushInterval() time.Duration {
	t.mu.RLock()
	ms := t.cfg.FlushIntervalMs
	sampleRate := t.cfg.SampleRate
	t.mu.RUnlock()
	if ms < 100 {
		ms = 2000
	}
	_ = sampleRate
	return time.Duration(ms) * time.Millisecond
}

func (t *Tracer) exportLoop() {
	defer t.wg.Done()
	t.mu.RLock()
	q := t.queue
	t.mu.RUnlock()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	batch := make([]*otlpSpan, 0, 128)
	lastFlush := time.Now()
	flush := func() {
		lastFlush = time.Now()
		if len(batch) == 0 {
			return
		}
		toSend := append([]*otlpSpan(nil), batch...)
		batch = batch[:0]
		t.sendBatch(toSend)
	}
	for {
		select {
		case sp := <-q:
			batch = append(batch, sp)
			if len(batch) >= t.batchSize() {
				flush()
			}
		case <-ticker.C:
			if time.Since(lastFlush) >= t.flushInterval() {
				flush()
			}
		case <-t.stopCh:
			for {
				select {
				case sp := <-q:
					batch = append(batch, sp)
				default:
					flush()
					return
				}
			}
		}
	}
}

func otlpAnyValue(v any) map[string]any {
	switch x := v.(type) {
	case string:
		return map[string]any{"stringValue": x}
	case bool:
		return map[string]any{"boolValue": x}
	case int:
		return map[string]any{"intValue": strconv.FormatInt(int64(x), 10)}
	case int64:
		return map[string]any{"intValue": strconv.FormatInt(x, 10)}
	case float64:
		return map[string]any{"doubleValue": x}
	default:
		return map[string]any{"stringValue": fmt.Sprint(x)}
	}
}

func (t *Tracer) otlpEndpoint() string {
	t.mu.RLock()
	raw := strings.TrimSpace(t.cfg.OTLPEndpoint)
	t.mu.RUnlock()
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/v1/traces") {
		u.Path = strings.TrimRight(u.Path, "/") + "/v1/traces"
	}
	return u.String()
}

func (t *Tracer) sendBatch(spans []*otlpSpan) {
	endpoint := t.otlpEndpoint()
	if endpoint == "" || len(spans) == 0 {
		return
	}
	t.mu.RLock()
	cfg := t.cfg
	client := t.client
	t.mu.RUnlock()
	svc := strings.TrimSpace(cfg.ServiceName)
	if svc == "" {
		svc = "airu"
	}
	otlpSpans := make([]map[string]any, 0, len(spans))
	for _, s := range spans {
		attrs := make([]map[string]any, 0, len(s.Attrs))
		for _, a := range s.Attrs {
			attrs = append(attrs, map[string]any{"key": a.Key, "value": otlpAnyValue(a.Value)})
		}
		sp := map[string]any{
			"traceId": s.TraceID, "spanId": s.SpanID, "name": s.Name, "kind": 2,
			"startTimeUnixNano": strconv.FormatInt(s.Start.UnixNano(), 10),
			"endTimeUnixNano":   strconv.FormatInt(s.End.UnixNano(), 10),
			"attributes":        attrs,
		}
		if s.ParentSpanID != "" {
			sp["parentSpanId"] = s.ParentSpanID
		}
		if s.StatusCode != 0 {
			st := map[string]any{"code": s.StatusCode}
			if s.StatusMsg != "" {
				st["message"] = s.StatusMsg
			}
			sp["status"] = st
		}
		otlpSpans = append(otlpSpans, sp)
	}
	payload := map[string]any{
		"resourceSpans": []any{map[string]any{
			"resource": map[string]any{"attributes": []any{
				map[string]any{"key": "service.name", "value": map[string]any{"stringValue": svc}},
				map[string]any{"key": "service.version", "value": map[string]any{"stringValue": util.Version}},
			}},
			"scopeSpans": []any{map[string]any{
				"scope": map[string]any{"name": "airu", "version": util.Version},
				"spans": otlpSpans,
			}},
		}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	retryMax := int(cfg.RetryMax)
	if retryMax < 0 {
		retryMax = 0
	}
	backoff := time.Duration(cfg.RetryBackoffMs) * time.Millisecond
	if backoff < 10*time.Millisecond {
		backoff = 200 * time.Millisecond
	}
	for attempt := 0; attempt <= retryMax; attempt++ {
		if attempt > 0 {
			select {
			case <-t.stopCh:
				// still allow one last quick attempt during shutdown? stop retrying
				return
			case <-time.After(backoff << (attempt - 1)):
			}
		}
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			atomic.AddUint64(&t.failed, 1)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range cfg.Headers {
			if strings.TrimSpace(k) != "" {
				req.Header.Set(k, v)
			}
		}
		if client == nil {
			client = http.DefaultClient
		}
		resp, err := client.Do(req)
		if err != nil {
			if attempt < retryMax {
				continue
			}
			atomic.AddUint64(&t.failed, 1)
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			atomic.AddUint64(&t.sent, uint64(len(spans)))
			return
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if !retryable || attempt >= retryMax {
			atomic.AddUint64(&t.failed, 1)
			return
		}
	}
}

// Close flushes pending spans and stops the exporter.
func (t *Tracer) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	started := t.started
	t.started = false
	t.mu.Unlock()
	if started {
		close(t.stopCh)
		t.wg.Wait()
	}
}
