// Command loadtest is a tiny stdlib-only load generator for Airu (or any OpenAI-compatible endpoint).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	url := flag.String("url", "http://127.0.0.1:8080/v1/chat/completions", "target OpenAI-compatible URL")
	model := flag.String("model", "chat-model", "model name")
	apiKey := flag.String("key", "", "gateway API key (sent as Authorization: Bearer)")
	concurrency := flag.Int("concurrency", 16, "concurrent workers")
	duration := flag.Duration("duration", 5*time.Second, "test duration")
	timeout := flag.Duration("timeout", 60*time.Second, "per-request timeout")
	stream := flag.Bool("stream", false, "request SSE streaming")
	prompt := flag.String("prompt", "hello", "user prompt")
	maxTokens := flag.Int("max-tokens", 0, "max_tokens (0 = omit)")
	flag.Parse()
	if *concurrency < 1 {
		fmt.Fprintln(os.Stderr, "concurrency must be >= 1")
		os.Exit(2)
	}
	payload := map[string]any{
		"model":    *model,
		"stream":   *stream,
		"messages": []any{map[string]any{"role": "user", "content": *prompt}},
	}
	if *maxTokens > 0 {
		payload["max_tokens"] = *maxTokens
	}
	body, _ := json.Marshal(payload)
	client := &http.Client{
		Timeout: *timeout,
		Transport: &http.Transport{
			MaxIdleConns:        *concurrency * 2,
			MaxIdleConnsPerHost: *concurrency * 2,
			MaxConnsPerHost:     *concurrency * 2,
			IdleConnTimeout:     90 * time.Second,
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), *duration)
	defer cancel()
	var total, success, failed int64
	var mu sync.Mutex
	latencies := make([]float64, 0, 4096)
	statuses := map[int]int64{}
	var wg sync.WaitGroup
	start := time.Now()
	for w := 0; w < *concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, *url, bytes.NewReader(body))
				if err != nil {
					return
				}
				req.Header.Set("Content-Type", "application/json")
				if *apiKey != "" {
					req.Header.Set("Authorization", "Bearer "+*apiKey)
				}
				t0 := time.Now()
				resp, err := client.Do(req)
				elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
				status := 0
				if err == nil {
					status = resp.StatusCode
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				atomic.AddInt64(&total, 1)
				ok := err == nil && status >= 200 && status < 400 && (ctx.Err() == nil)
				if ok {
					atomic.AddInt64(&success, 1)
				} else if ctx.Err() == nil {
					atomic.AddInt64(&failed, 1)
				}
				mu.Lock()
				if ctx.Err() == nil || ok {
					latencies = append(latencies, elapsed)
				}
				statuses[status]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start).Seconds()
	if elapsed <= 0 {
		elapsed = 0.001
	}
	sort.Float64s(latencies)
	pct := func(p float64) float64 {
		if len(latencies) == 0 {
			return 0
		}
		idx := int(float64(len(latencies)-1) * p)
		if idx < 0 {
			idx = 0
		}
		return latencies[idx]
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Airu loadtest\n")
	fmt.Fprintf(&sb, "target: %s model=%s concurrency=%d duration=%.2fs\n", *url, *model, *concurrency, elapsed)
	fmt.Fprintf(&sb, "requests: %d  success: %d  failed: %d  RPS: %.1f\n", total, success, failed, float64(total)/elapsed)
	fmt.Fprintf(&sb, "latency(ms): p50=%.1f p90=%.1f p95=%.1f p99=%.1f max=%.1f\n", pct(0.50), pct(0.90), pct(0.95), pct(0.99), pct(1.0))
	fmt.Fprintf(&sb, "status: ")
	keys := make([]int, 0, len(statuses))
	for k := range statuses {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		fmt.Fprintf(&sb, "%d=%d ", k, statuses[k])
	}
	fmt.Fprintln(&sb)
	fmt.Print(sb.String())
}
