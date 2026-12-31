package prom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseVllmMetrics(t *testing.T) {
	text := `# HELP vllm:num_requests_running Number of requests running
vllm:num_requests_running{model_name="a",engine="0"} 3
vllm:num_requests_running{model_name="a",engine="1"} 2
vllm:num_requests_waiting{model_name="a"} 1
vllm:kv_cache_usage_perc{model_name="a",engine="0"} 0.42
vllm:kv_cache_usage_perc{model_name="a",engine="1"} 0.61
other_metric 99
`
	m := ParseVllmMetrics(text)
	if !m.Found || m.Running == nil || *m.Running != 5 {
		t.Fatalf("running sum wrong: %+v", m)
	}
	if m.Waiting == nil || *m.Waiting != 1 {
		t.Fatalf("waiting wrong: %+v", m)
	}
	if m.KVCache == nil || *m.KVCache != 61 {
		t.Fatalf("kv max percent wrong: %+v", m)
	}
	if m.Metrics["running"] != "vllm:num_requests_running" || m.Metrics["kvCache"] != "vllm:kv_cache_usage_perc" {
		t.Fatalf("metric names wrong: %+v", m.Metrics)
	}

	// 旧指标名 + 百分比直接上报
	legacy := "vllm_num_requests_running 4\nvllm_num_requests_waiting 2\nvllm_gpu_cache_usage_perc 73.5\n"
	m2 := ParseVllmMetrics(legacy)
	if m2.Running == nil || *m2.Running != 4 || m2.Waiting == nil || *m2.Waiting != 2 || m2.KVCache == nil || *m2.KVCache != 73.5 {
		t.Fatalf("legacy parse wrong: %+v", m2)
	}
	if m2.Metrics["kvCache"] != "vllm_gpu_cache_usage_perc" {
		t.Fatalf("legacy metric name wrong: %+v", m2.Metrics)
	}

	none := ParseVllmMetrics("foo 1\nbar 2\n")
	if none.Found || none.Running != nil || none.Waiting != nil || none.KVCache != nil {
		t.Fatalf("empty parse should not find metrics: %+v", none)
	}

	p, ok := NormalizePercent(0.5)
	if !ok || p != 50 {
		t.Fatalf("NormalizePercent(0.5) = %v %v", p, ok)
	}
	p, ok = NormalizePercent(42)
	if !ok || p != 42 {
		t.Fatalf("NormalizePercent(42) = %v %v", p, ok)
	}
}

func TestParseTargetList(t *testing.T) {
	cases := []struct {
		raw  any
		want []string
	}{
		{"10.0.0.1:9100", []string{"10.0.0.1:9100"}},
		{"10.0.0.1:9100, 10.0.0.2:9100\n10.0.0.1:9100，10.0.0.3", []string{"10.0.0.1:9100", "10.0.0.2:9100", "10.0.0.3"}},
		{[]any{"10.0.0.1", " 10.0.0.2 ", ""}, []string{"10.0.0.1", "10.0.0.2"}},
		{" , ，", []string{}},
		{nil, []string{}},
		{"10.0.1.11-14:9100", []string{"10.0.1.11:9100", "10.0.1.12:9100", "10.0.1.13:9100", "10.0.1.14:9100"}},
		{"10.0.1.11-13", []string{"10.0.1.11", "10.0.1.12", "10.0.1.13"}},
		{"10.0.1.11-10.0.1.12:8000", []string{"10.0.1.11:8000", "10.0.1.12:8000"}},
		{"10.0.1.8/30", []string{"10.0.1.8", "10.0.1.9", "10.0.1.10", "10.0.1.11"}},
		{"llm-01:8000, 10.0.1.11-12:8000", []string{"llm-01:8000", "10.0.1.11:8000", "10.0.1.12:8000"}},
	}
	for _, tc := range cases {
		got, err := ParseTargetListAny(tc.raw)
		if err != nil {
			t.Fatalf("ParseTargetListAny(%v): %v", tc.raw, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("ParseTargetListAny(%v) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	bad := []struct {
		raw any
		re  string
	}{
		{strings.Repeat("a", 256), "过长"},
		{"bad\u0001target", "控制字符"},
		{strings.Join(makeTargets(65), ","), "不能超过 64 个"},
		{"10.0.1.14-11", "IP 段无效"},
		{"10.0.1.11-10.0.2.14", "前三段需一致"},
		{"10.0.1.0/24", "过大"},
	}
	for _, tc := range bad {
		if _, err := ParseTargetListAny(tc.raw); err == nil || !strings.Contains(err.Error(), tc.re) {
			t.Fatalf("expected error containing %q for %v, got %v", tc.re, tc.raw, err)
		}
	}
}

func makeTargets(n int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, "target-"+strconv.Itoa(i))
	}
	return out
}

func TestChipListAndTemplateQueries(t *testing.T) {
	chips, err := ParseChipList("0,1, 2-4,1")
	if err != nil || !reflect.DeepEqual(chips, []string{"0", "1", "2", "3", "4"}) {
		t.Fatalf("parse chips wrong: %v %v", chips, err)
	}
	if _, err := ParseChipList("5-2"); err == nil || !strings.Contains(err.Error(), "范围无效") {
		t.Fatalf("expected range error, got %v", err)
	}
	sel, _ := BuildChipSelector("id", "")
	if sel != "" {
		t.Fatalf("empty chips selector should be empty")
	}
	sel, _ = BuildChipSelector("id", "0-2,5")
	if sel != `, id=~"0|1|2|5"` {
		t.Fatalf("selector = %q", sel)
	}
	sel, _ = BuildChipSelector("", "0,1")
	if sel != "" {
		t.Fatalf("empty label should produce empty selector")
	}

	dsQueries := DefaultQueries
	npu, err := ResolveNPUQueries("ds1", "id", dsQueries, true, "10.0.1.11-12:9100", "0,1")
	if err != nil {
		t.Fatalf("resolve npu: %v", err)
	}
	if len(npu) != 6 {
		t.Fatalf("expected 6 npu queries, got %d", len(npu))
	}
	want := `avg(accelerator_utilization{instance="10.0.1.11:9100", id=~"0|1"})`
	if npu[0].Query != want || npu[0].Target != "10.0.1.11:9100" {
		t.Fatalf("npu query = %q target=%q", npu[0].Query, npu[0].Target)
	}

	multi, err := ResolveVllmQueries("ds1", dsQueries, "10.0.1.11-12:8000", "http://x:8000")
	if err != nil {
		t.Fatalf("resolve vllm: %v", err)
	}
	if len(multi) != 8 {
		t.Fatalf("expected 8 vllm queries (4 metrics × 2 targets), got %d", len(multi))
	}
	if multi[0].Query != `sum(vllm:num_requests_running{instance="10.0.1.11:8000"}) or sum(vllm_num_requests_running{instance="10.0.1.11:8000"})` {
		t.Fatalf("vllm query = %q", multi[0].Query)
	}
	defT, err := ResolveVllmQueries("ds1", dsQueries, "", "http://10.0.0.5:8000/v1")
	if err != nil || len(defT) != 4 || defT[0].Target != "10.0.0.5:8000" {
		t.Fatalf("default vllm target wrong: %+v %v", defT, err)
	}

	emptyDs := Queries{}
	modelQ, err := ResolveVllmModelQueries("prom-main", "llama_3_8b")
	if err != nil || len(modelQ) != 4 {
		t.Fatalf("model queries wrong: %+v %v", modelQ, err)
	}
	mr := modelQ[0]
	for _, label := range []string{"model_name", "model", "served_model_name", "modelName", "model_id", "deployment"} {
		if !strings.Contains(mr.Query, `vllm:num_requests_running{`+label+`="llama_3_8b"}`) {
			t.Fatalf("missing label %s in %q", label, mr.Query)
		}
		if !strings.Contains(mr.Query, `vllm_num_requests_running{`+label+`="llama_3_8b"}`) {
			t.Fatalf("missing legacy metric for label %s in %q", label, mr.Query)
		}
	}
	if !strings.HasPrefix(mr.Query, "sum(") || !strings.Contains(mr.Query, " or ") {
		t.Fatalf("running query shape wrong: %q", mr.Query)
	}
	mkv := modelQ[2]
	for _, name := range VLLMKVCacheMetrics {
		if !strings.Contains(mkv.Query, name+`{model_name="llama_3_8b"}`) {
			t.Fatalf("missing kv metric %s in %q", name, mkv.Query)
		}
	}
	wantWaiting := `sum(vllm:num_requests_waiting{model_name="llama_3_8b"} or vllm:num_requests_waiting{model="llama_3_8b"} or vllm:num_requests_waiting{served_model_name="llama_3_8b"} or vllm:num_requests_waiting{modelName="llama_3_8b"} or vllm:num_requests_waiting{model_id="llama_3_8b"} or vllm:num_requests_waiting{deployment="llama_3_8b"}) or sum(vllm_num_requests_waiting{model_name="llama_3_8b"} or vllm_num_requests_waiting{model="llama_3_8b"} or vllm_num_requests_waiting{served_model_name="llama_3_8b"} or vllm_num_requests_waiting{modelName="llama_3_8b"} or vllm_num_requests_waiting{model_id="llama_3_8b"} or vllm_num_requests_waiting{deployment="llama_3_8b"})`
	if BuildVllmModelQuery("vllmWaiting", "llama_3_8b") != wantWaiting {
		t.Fatalf("waiting model query mismatch: %q", BuildVllmModelQuery("vllmWaiting", "llama_3_8b"))
	}
	if got, _ := ResolveVllmModelQueries("prom-main", ""); len(got) != 0 {
		t.Fatalf("empty target should produce no model queries")
	}
	_ = emptyDs
}

func TestQueryPrometheus(t *testing.T) {
	var gotPath, gotQuery, gotAuth, gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("query")
		gotAuth = r.Header.Get("Authorization")
		gotHost = r.Host
		if gotQuery == "bad" {
			w.WriteHeader(500)
			_, _ = w.Write([]byte("  boom\n details "))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1700000000,"12.5"]},{"metric":{"x":"y"},"value":[1700000000,3]}]}}`))
	}))
	defer srv.Close()
	hostPort := strings.TrimPrefix(srv.URL, "http://")
	port := hostPort[strings.LastIndex(hostPort, ":"):]

	ds := DatasourceSpec{
		URL: "http://prom.internal.test" + port, TimeoutMs: 2000, Auth: "bearer", Token: "tok",
		HostHeader: "prom.example.local", Hosts: map[string]string{"prom.internal.test": "127.0.0.1"},
	}
	res, err := QueryPrometheus(context.Background(), ds, "vector(1)", 2*time.Second, NewHTTPClient(ds))
	if err != nil {
		t.Fatalf("query failed: %v", err)
	}
	if gotPath != "/api/v1/query" || gotQuery != "vector(1)" || gotAuth != "Bearer tok" || gotHost != "prom.example.local" {
		t.Fatalf("request fields wrong: path=%q q=%q auth=%q host=%q", gotPath, gotQuery, gotAuth, gotHost)
	}
	if !reflect.DeepEqual(res.Values, []float64{12.5, 3}) {
		t.Fatalf("values = %v", res.Values)
	}

	ds.Auth = "basic"
	ds.Username = "user"
	ds.Password = "pass"
	if _, err := QueryPrometheus(context.Background(), ds, "vector(1)", 2*time.Second, NewHTTPClient(ds)); err != nil {
		t.Fatalf("basic query failed: %v", err)
	}
	if gotAuth != "Basic dXNlcjpwYXNz" {
		t.Fatalf("basic auth header wrong: %q", gotAuth)
	}

	if _, err := QueryPrometheus(context.Background(), ds, "bad", 2*time.Second, NewHTTPClient(ds)); err == nil || !strings.Contains(err.Error(), "Prometheus HTTP 500") || !strings.Contains(err.Error(), "boom details") {
		t.Fatalf("expected HTTP error, got %v", err)
	}

	// TLS：insecure=false 失败，insecure=true 成功
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}))
	defer tlsSrv.Close()
	tlsDS := DatasourceSpec{URL: tlsSrv.URL, TimeoutMs: 2000}
	if _, err := QueryPrometheus(context.Background(), tlsDS, "vector(1)", 2*time.Second, NewHTTPClient(tlsDS)); err == nil {
		t.Fatalf("expected TLS verify failure when insecure=false")
	}
	tlsDS.Insecure = true
	if _, err := QueryPrometheus(context.Background(), tlsDS, "vector(1)", 2*time.Second, NewHTTPClient(tlsDS)); err != nil {
		t.Fatalf("insecure TLS should succeed: %v", err)
	}

	// TestDatasource 返回 map 可 JSON 序列化
	okRes := TestDatasource(context.Background(), DatasourceSpec{URL: srv.URL, Auth: "bearer", Token: "tok"}, 1500)
	if okRes["ok"] != true {
		t.Fatalf("TestDatasource ok should be true: %+v", okRes)
	}
	if _, err := json.Marshal(okRes); err != nil {
		t.Fatalf("marshal TestDatasource: %v", err)
	}
	failRes := TestDatasource(context.Background(), DatasourceSpec{URL: "http://127.0.0.1:1", TimeoutMs: 500}, 500)
	if failRes["ok"] != false || failRes["error"] == nil {
		t.Fatalf("TestDatasource failure wrong: %+v", failRes)
	}
}

func TestParseVllmPrefixCacheMetricsGo(t *testing.T) {
	gauge := "# HELP vllm:gpu_prefix_cache_hit_rate hit rate\nvllm:gpu_prefix_cache_hit_rate{model_name=\"m\"} 0.42\nvllm:num_requests_running{model_name=\"m\"} 2\n"
	p := ParseVllmMetrics(gauge)
	if p.PrefixCacheHit == nil || *p.PrefixCacheHit != 42 || !p.Found {
		t.Fatalf("gauge prefix hit rate wrong: %+v", p)
	}
	counters := "vllm:prefix_cache_queries_total{model_name=\"m\"} 100\nvllm:prefix_cache_hits_total{model_name=\"m\"} 35\nvllm:num_requests_waiting{model_name=\"m\"} 1\n"
	p2 := ParseVllmMetrics(counters)
	if p2.PrefixCacheHit == nil || *p2.PrefixCacheHit != 35 || !p2.Found {
		t.Fatalf("counter prefix hit rate wrong: %+v", p2)
	}
	p3 := ParseVllmMetrics("vllm:prefix_cache_queries 0\nvllm:prefix_cache_hits 0\n")
	if p3.PrefixCacheHit != nil {
		t.Fatalf("zero queries should not produce hit rate: %+v", p3.PrefixCacheHit)
	}
}
