package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func mustDecode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return m
}

func fullValidRaw() map[string]any {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(`{
		"version": 1,
		"datasources": [{
			"id": "prom-main", "name": "主普罗", "url": "http://127.0.0.1:9090/", "auth": "none", "chipLabel": "id"
		}],
		"upstreams": [
			{"id": "u1", "name": "Node-01", "baseUrl": "http://10.0.0.11:8000/",
			 "monitor": {"npuEnabled": true, "npuSourceId": "prom-main", "npuTarget": "10.0.0.11:9100", "npuChips": "0-3", "vllmMode": "auto"}},
			{"id": "u2", "name": "Node-02", "baseUrl": "http://10.0.0.12:8000",
			 "monitor": {"npuEnabled": false, "vllmMode": "direct"}}
		],
		"models": [
			{"name": "llama-3-8b", "upstreams": ["u1", "u2"]},
			{"name": "llama-3-70b", "upstreams": ["u1"]}
		]
	}`))
	dec.UseNumber()
	_ = dec.Decode(&m)
	return m
}

func mustNormalize(t *testing.T, raw map[string]any) *Config {
	t.Helper()
	cfg, err := NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	return cfg
}

func TestNormalizeDefaults(t *testing.T) {
	cfg := mustNormalize(t, fullValidRaw())
	if cfg.Datasources[0].URL != "http://127.0.0.1:9090" {
		t.Fatalf("url not trimmed: %q", cfg.Datasources[0].URL)
	}
	if cfg.Upstreams[0].BaseURL != "http://10.0.0.11:8000" {
		t.Fatalf("baseUrl not trimmed: %q", cfg.Upstreams[0].BaseURL)
	}
	if cfg.Upstreams[0].Monitor.VllmMatchMode != "instance" || cfg.Upstreams[0].Monitor.VllmMode != "auto" {
		t.Fatalf("monitor defaults wrong: %+v", cfg.Upstreams[0].Monitor)
	}
	if cfg.Upstreams[0].Weight != 1 || !cfg.Upstreams[0].Enabled || cfg.Upstreams[1].Weight != 1 {
		t.Fatalf("upstream defaults wrong")
	}
	if len(cfg.Listeners) != 0 {
		t.Fatalf("listeners should default empty")
	}
	s := cfg.Scheduler
	if s.Weights.Waiting != 1.0 || s.Weights.Running != 0.4 {
		t.Fatalf("weights defaults wrong: %+v", s.Weights)
	}
	if s.FullScale.Waiting != 4 || s.FullScale.Running != 32 {
		t.Fatalf("fullScale defaults wrong: %+v", s.FullScale)
	}
	if !reflect.DeepEqual(s.RetryOnStatuses, []float64{502, 503, 504}) {
		t.Fatalf("retry defaults wrong: %v", s.RetryOnStatuses)
	}
	if !cfg.Affinity.Enabled || !cfg.Affinity.ContentHash || cfg.Affinity.StreamOnly || cfg.Affinity.TtlMs != 1800000 || cfg.Affinity.MaxEntries != 20000 {
		t.Fatalf("affinity defaults wrong: %+v", cfg.Affinity)
	}
	if len(cfg.Affinity.Headers) == 0 || len(cfg.Affinity.BodyFields) == 0 {
		t.Fatalf("affinity default lists empty")
	}
	dp := cfg.DynamicPool
	if !dp.Enabled || dp.MinConcurrency != 4 || dp.MaxConcurrency != 0 || dp.InitialConcurrency != 0 ||
		dp.OverloadConcurrency != 1 || dp.DecreaseFactor != 0.5 || dp.RecoveryIntervalMs != 2000 ||
		dp.RecoveryStep != 0 || dp.QueueTimeoutMs != 30000 || dp.MaxQueue != 2000 ||
		!dp.MetricPressure || dp.PressureStart != 0.6 {
		t.Fatalf("dynamicPool defaults wrong: %+v", dp)
	}
	rl := cfg.RateLimit
	if !rl.Enabled || !rl.KeyFallbackToIP || rl.WindowMs != 60000 || rl.RpmPerKey != 0 || rl.RpmGlobal != 0 ||
		rl.TpmPerKey != 0 || rl.TpmGlobal != 0 || rl.ConcurrencyPerKey != 0 || rl.ConcurrencyGlobal != 0 ||
		rl.MaxPromptTokens != 0 || rl.MaxOutputTokens != 0 || len(rl.KeyHeaders) != 3 ||
		rl.DailyRequestsPerKey != 0 || rl.DailyRequestsGlobal != 0 || rl.DailyTokensPerKey != 0 || rl.DailyTokensGlobal != 0 ||
		rl.MonthlyRequestsPerKey != 0 || rl.MonthlyRequestsGlobal != 0 || rl.MonthlyTokensPerKey != 0 || rl.MonthlyTokensGlobal != 0 ||
		rl.KeyHeaders[0] != "authorization" || rl.KeyHeaders[1] != "x-api-key" || rl.KeyHeaders[2] != "x-user-id" {
		t.Fatalf("rateLimit defaults wrong: %+v", rl)
	}
	if !cfg.IPBlock.Enabled || len(cfg.IPBlock.Rules) != 0 {
		t.Fatalf("ipBlock defaults wrong: %+v", cfg.IPBlock)
	}
	vp := cfg.VIP
	if !vp.Enabled || len(vp.Tokens) != 0 || !vp.BypassRateLimit || !vp.BypassTokenCaps || !vp.PoolPriority || vp.PoolReserve != 2 {
		t.Fatalf("vip defaults wrong: %+v", vp)
	}
	rp := cfg.Report
	if !rp.Enabled || rp.SampleIntervalMs != 5000 || rp.HistoryHours != 24 || rp.MaxSessions != 20 ||
		rp.MaxSessionHours != 12 || rp.AutoPeakEnabled || len(rp.AutoPeakWindows) != 0 {
		t.Fatalf("report defaults wrong: %+v", rp)
	}

	// queries 显式给部分键：其余留空（显式禁用）
	raw := fullValidRaw()
	raw["datasources"].([]any)[0].(map[string]any)["queries"] = map[string]any{
		"npuUtil": "avg(x{a=\"{target}\"})", "npuHbm": "",
	}
	cfg2 := mustNormalize(t, raw)
	if cfg2.Datasources[0].Queries.NpuUtil != "avg(x{a=\"{target}\"})" || cfg2.Datasources[0].Queries.NpuHbm != "" || cfg2.Datasources[0].Queries.NpuTemp != "" {
		t.Fatalf("explicit partial queries wrong: %+v", cfg2.Datasources[0].Queries)
	}
}

func TestLegacyConfigDefaults(t *testing.T) {
	raw := fullValidRaw()
	raw["scheduler"] = map[string]any{
		"weights": map[string]any{"kvCache": 1, "waiting": 0.8, "npuUtil": 0.5, "npuHbm": 0.4, "npuTemp": 0.3, "inflight": 1},
	}
	cfg := mustNormalize(t, raw)
	if cfg.Scheduler.Weights.Waiting != 0.8 {
		t.Fatalf("custom waiting should be preserved, got %v", cfg.Scheduler.Weights.Waiting)
	}
	if cfg.Scheduler.Weights.Running != 0.4 {
		t.Fatalf("running should default to 0.4, got %v", cfg.Scheduler.Weights.Running)
	}
	if cfg.Scheduler.FullScale.Waiting != 4 || cfg.Scheduler.FullScale.Running != 32 {
		t.Fatalf("fullScale should default, got %+v", cfg.Scheduler.FullScale)
	}
}

func TestMonitorAndListenerNormalization(t *testing.T) {
	raw := fullValidRaw()
	mon := raw["upstreams"].([]any)[0].(map[string]any)["monitor"].(map[string]any)
	mon["npuChips"] = ""
	mon["npuTarget"] = "10.0.0.11:9100, 10.0.0.12:9100，10.0.0.11:9100"
	cfg := mustNormalize(t, raw)
	if cfg.Upstreams[0].Monitor.NpuTarget != "10.0.0.11:9100,10.0.0.12:9100" {
		t.Fatalf("npuTarget normalize wrong: %q", cfg.Upstreams[0].Monitor.NpuTarget)
	}
	mon["npuTarget"] = []any{"10.0.0.21", "10.0.0.22"}
	cfg = mustNormalize(t, raw)
	if cfg.Upstreams[0].Monitor.NpuTarget != "10.0.0.21,10.0.0.22" {
		t.Fatalf("array npuTarget wrong: %q", cfg.Upstreams[0].Monitor.NpuTarget)
	}
	mon["npuTarget"] = "10.0.0.11-12:9100"
	mon["vllmTarget"] = "10.0.0.11-12:8000"
	cfg = mustNormalize(t, raw)
	if cfg.Upstreams[0].Monitor.NpuTarget != "10.0.0.11:9100,10.0.0.12:9100" {
		t.Fatalf("range npuTarget wrong: %q", cfg.Upstreams[0].Monitor.NpuTarget)
	}
	if cfg.Upstreams[0].Monitor.VllmTarget != "10.0.0.11:8000,10.0.0.12:8000" {
		t.Fatalf("range vllmTarget wrong: %q", cfg.Upstreams[0].Monitor.VllmTarget)
	}
	mon["npuTarget"] = "10.0.0.11:9100"
	mon["vllmMode"] = "prom"
	mon["vllmSourceId"] = "prom-main"
	mon["vllmMatchMode"] = "model"
	mon["vllmTarget"] = ""
	if _, err := NormalizeConfig(raw); err == nil || !strings.Contains(err.Error(), "按模型名") {
		t.Fatalf("model mode requires target, got %v", err)
	}
	mon["vllmTarget"] = "llama_3_8b"
	cfg = mustNormalize(t, raw)
	if cfg.Upstreams[0].Monitor.VllmMatchMode != "model" || cfg.Upstreams[0].Monitor.VllmTarget != "llama_3_8b" {
		t.Fatalf("model mode normalize wrong: %+v", cfg.Upstreams[0].Monitor)
	}

	// listeners
	rawL := fullValidRaw()
	rawL["listeners"] = []any{
		map[string]any{"port": 8081, "host": " 127.0.0.1 ", "models": []any{"llama-3-8b", "llama-3-8b", " llama-3-70b "}},
		map[string]any{"port": "8082", "models": []any{}},
	}
	cfgL := mustNormalize(t, rawL)
	if len(cfgL.Listeners) != 2 || cfgL.Listeners[0].Host != "127.0.0.1" || cfgL.Listeners[0].Port != 8081 {
		t.Fatalf("listeners normalize wrong: %+v", cfgL.Listeners)
	}
	if !reflect.DeepEqual(cfgL.Listeners[0].Models, []string{"llama-3-8b", "llama-3-70b"}) {
		t.Fatalf("listener models wrong: %v", cfgL.Listeners[0].Models)
	}
	if cfgL.Listeners[1].Port != 8082 || len(cfgL.Listeners[1].Models) != 0 {
		t.Fatalf("listener 2 wrong: %+v", cfgL.Listeners[1])
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"missing upstream", func(c map[string]any) {
			c["models"].([]any)[0].(map[string]any)["upstreams"] = []any{"nope"}
		}, "引用了不存在的服务实例：nope"},
		{"dup upstream id", func(c map[string]any) {
			c["upstreams"].([]any)[1].(map[string]any)["id"] = "u1"
		}, "服务实例 ID 重复：u1"},
		{"dup model", func(c map[string]any) {
			c["models"] = append(c["models"].([]any), map[string]any{"name": "llama-3-8b", "upstreams": []any{"u1"}})
		}, "模型名称重复"},
		{"npu target missing", func(c map[string]any) {
			c["upstreams"].([]any)[0].(map[string]any)["monitor"].(map[string]any)["npuTarget"] = ""
		}, "至少一个 NPU 实例标识"},
		{"prom source required", func(c map[string]any) {
			c["upstreams"].([]any)[1].(map[string]any)["monitor"].(map[string]any)["vllmMode"] = "prom"
		}, "必须选择 vLLM 数据源"},
		{"missing vllm source", func(c map[string]any) {
			c["upstreams"].([]any)[1].(map[string]any)["monitor"].(map[string]any)["vllmSourceId"] = "missing"
		}, "引用了不存在的 vLLM 数据源"},
		{"bearer token", func(c map[string]any) {
			c["datasources"].([]any)[0].(map[string]any)["auth"] = "bearer"
		}, "必须填写 Token"},
		{"basic username", func(c map[string]any) {
			m := c["datasources"].([]any)[0].(map[string]any)
			m["auth"] = "basic"
			m["username"] = ""
		}, "必须填写用户名"},
		{"hosts bad ip", func(c map[string]any) {
			c["datasources"].([]any)[0].(map[string]any)["hosts"] = map[string]any{"a.b.com": "not-an-ip"}
		}, "不是有效 IP"},
		{"chip label bad", func(c map[string]any) {
			c["datasources"].([]any)[0].(map[string]any)["chipLabel"] = "bad label"
		}, "芯片标签名无效"},
		{"weight too small", func(c map[string]any) {
			c["upstreams"].([]any)[0].(map[string]any)["weight"] = 0
		}, "调度权重 不能小于 0.1"},
		{"threshold bad", func(c map[string]any) {
			c["scheduler"] = mustDecode(t, `{"thresholds":{"kvCache":0}}`)
		}, "阈值·KV Cache 过载"},
		{"fullScale bad", func(c map[string]any) {
			c["scheduler"] = mustDecode(t, `{"fullScale":{"waiting":0,"running":32}}`)
		}, "排队满值（归一化） 不能小于 1"},
		{"vllm mode bad", func(c map[string]any) {
			c["upstreams"].([]any)[0].(map[string]any)["monitor"].(map[string]any)["vllmMode"] = "bogus"
		}, "vLLM 指标模式无效"},
		{"model no upstream", func(c map[string]any) {
			c["models"] = []any{map[string]any{"name": "x", "upstreams": []any{}}}
		}, "至少需要关联一个服务实例"},
		{"empty queries", func(c map[string]any) {
			c["datasources"].([]any)[0].(map[string]any)["queries"] = map[string]any{
				"npuUtil": "", "npuHbm": "", "npuTemp": "", "vllmRunning": "", "vllmWaiting": "", "vllmKvCache": "",
			}
		}, "至少需要填写一条 PromQL"},
		{"listener unknown model", func(c map[string]any) {
			c["listeners"] = []any{map[string]any{"port": 8081, "models": []any{"nope"}}}
		}, "引用了不存在的模型：nope"},
		{"listener duplicate port", func(c map[string]any) {
			c["listeners"] = []any{map[string]any{"port": 8081}, map[string]any{"port": 8081}}
		}, "监听端口重复：8081"},
		{"listener bad port", func(c map[string]any) {
			c["listeners"] = []any{map[string]any{"port": 70000}}
		}, "端口无效"},
		{"listeners not array", func(c map[string]any) {
			c["listeners"] = "8081"
		}, "listeners 必须是数组"},
		{"affinity ttl too small", func(c map[string]any) {
			c["affinity"] = map[string]any{"ttlMs": 500}
		}, "会话亲和 TTL（ms） 不能小于 1000"},
		{"affinity bad header name", func(c map[string]any) {
			c["affinity"] = map[string]any{"headers": []any{"bad header"}}
		}, "会话 ID 请求头中存在无效名称"},
		{"affinity maxEntries bad", func(c map[string]any) {
			c["affinity"] = map[string]any{"maxEntries": 10}
		}, "会话亲和最大条目数 不能小于 100"},
		{"dynamic pool min bad", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"minConcurrency": 0}
		}, "动态连接池最小并发上限 不能小于 1"},
		{"dynamic pool overload greater than min", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"minConcurrency": 2, "overloadConcurrency": 3}
		}, "重载并发上限不能大于最小并发上限"},
		{"dynamic pool max greater than proxy", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"maxConcurrency": 600}
		}, "最大并发上限不能大于每实例最大连接数"},
		{"dynamic pool max less than min", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"minConcurrency": 8, "maxConcurrency": 4}
		}, "最大并发上限不能小于最小并发上限"},
		{"dynamic pool initial less than min", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"minConcurrency": 4, "initialConcurrency": 2}
		}, "初始并发上限不能小于最小并发上限"},
		{"dynamic pool decrease factor bad", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"decreaseFactor": 1.2}
		}, "失败下调系数 不能大于 0.99"},
		{"dynamic pool recovery interval bad", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"recoveryIntervalMs": 50}
		}, "恢复间隔（ms） 不能小于 100"},
		{"dynamic pool queue timeout bad", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"queueTimeoutMs": -1}
		}, "排队超时"},
		{"dynamic pool max queue bad", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"maxQueue": 200000}
		}, "最大排队数"},
		{"dynamic pool pressure start bad", func(c map[string]any) {
			c["dynamicPool"] = map[string]any{"pressureStart": 0.99}
		}, "压力起始比例 不能大于 0.95"},
		{"rate limit window bad", func(c map[string]any) {
			c["rateLimit"] = map[string]any{"windowMs": 500}
		}, "限流窗口时长（ms） 不能小于 1000"},
		{"rate limit rpm negative", func(c map[string]any) {
			c["rateLimit"] = map[string]any{"rpmPerKey": -1}
		}, "每 key 请求频率上限（RPM，0=不限） 不能小于 0"},
		{"rate limit header invalid", func(c map[string]any) {
			c["rateLimit"] = map[string]any{"keyHeaders": []any{"bad header"}}
		}, "限流 key 请求头中存在无效名称"},
		{"daily requests negative", func(c map[string]any) {
			c["rateLimit"] = map[string]any{"dailyRequestsPerKey": -1}
		}, "每 key 每日请求限额（0=不限） 不能小于 0"},
		{"monthly tokens over max", func(c map[string]any) {
			c["rateLimit"] = map[string]any{"monthlyTokensGlobal": 1e16}
		}, "全局每月 Token 限额（0=不限） 不能大于"},
		{"ip block rule invalid", func(c map[string]any) {
			c["ipBlock"] = map[string]any{"enabled": true, "rules": []any{"not-an-ip"}}
		}, "IP 屏蔽规则无效"},
		{"ip block cidr prefix invalid", func(c map[string]any) {
			c["ipBlock"] = map[string]any{"rules": []any{"10.0.0.0/99"}}
		}, "IP 屏蔽规则无效"},
		{"ip block range order invalid", func(c map[string]any) {
			c["ipBlock"] = map[string]any{"rules": []any{"192.168.1.20-192.168.1.10"}}
		}, "IP 屏蔽规则无效"},
		{"vip reserve negative", func(c map[string]any) {
			c["vip"] = map[string]any{"poolReserve": -1}
		}, "VIP 每实例预留并发槽位 不能小于 0"},
		{"vip reserve too large", func(c map[string]any) {
			c["vip"] = map[string]any{"poolReserve": 1001}
		}, "VIP 每实例预留并发槽位 不能大于 1000"},
		{"vip token invalid", func(c map[string]any) {
			c["vip"] = map[string]any{"tokens": []any{"bad\u0001token"}}
		}, "VIP Token 中存在无效值"},
		{"report sample interval bad", func(c map[string]any) {
			c["report"] = map[string]any{"sampleIntervalMs": 500}
		}, "报表采样间隔（ms） 不能小于 1000"},
		{"report history hours bad", func(c map[string]any) {
			c["report"] = map[string]any{"historyHours": 999}
		}, "报表历史保留时长（小时） 不能大于 168"},
		{"report peak window bad", func(c map[string]any) {
			c["report"] = map[string]any{"autoPeakWindows": []any{"25:00-02:00"}}
		}, "高峰自动记录时段格式无效"},
		{"report peak window same", func(c map[string]any) {
			c["report"] = map[string]any{"autoPeakWindows": []any{"09:00-09:00"}}
		}, "高峰自动记录时段格式无效"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := fullValidRaw()
			tc.mutate(raw)
			_, err := NormalizeConfig(raw)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			ce, ok := err.(*ConfigError)
			if !ok {
				t.Fatalf("expected *ConfigError, got %T %v", err, err)
			}
			if !strings.Contains(ce.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", ce.Error(), tc.want)
			}
		})
	}
	// 节点级数据源 + 填了卡号
	raw := fullValidRaw()
	raw["datasources"].([]any)[0].(map[string]any)["chipLabel"] = ""
	_, err := NormalizeConfig(raw)
	if err == nil || !strings.Contains(err.Error(), "未设置芯片标签名") {
		t.Fatalf("expected chipLabel error, got %v", err)
	}
	// 缺少 NPU 卡号时节点级数据源允许
	raw2 := fullValidRaw()
	raw2["datasources"].([]any)[0].(map[string]any)["chipLabel"] = ""
	raw2["upstreams"].([]any)[0].(map[string]any)["monitor"].(map[string]any)["npuChips"] = ""
	if _, err := NormalizeConfig(raw2); err != nil {
		t.Fatalf("node-level datasource without chips should be valid: %v", err)
	}
}

func TestSaveLoadAtomic(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	cfg := mustNormalize(t, fullValidRaw())
	if err := SaveConfigAtomic(file, cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("config file missing")
	}
	raw, _ := os.ReadFile(file)
	if !strings.Contains(string(raw), `"models"`) {
		t.Fatalf("saved content unexpected")
	}
	// 第二次保存触发 .bak
	cfg2 := *cfg
	cfg2.Models = []ModelRoute{{Name: "m2", Enabled: true, Upstreams: []string{"u1"}}}
	if err := SaveConfigAtomic(file, &cfg2); err != nil {
		t.Fatalf("save2: %v", err)
	}
	if _, err := os.Stat(file + ".bak"); err != nil {
		t.Fatalf("backup .bak missing")
	}
	bakRaw, _ := os.ReadFile(file + ".bak")
	bak, err := ParseConfigJSON(bakRaw)
	if err != nil || bak.Models[0].Name != "llama-3-8b" {
		t.Fatalf("backup content wrong: %v", err)
	}
	loaded, created, err := LoadOrCreateConfig(file)
	if err != nil || created || loaded.Models[0].Name != "m2" {
		t.Fatalf("load wrong: cfg=%+v created=%v err=%v", loaded, created, err)
	}
	// 不存在则创建默认配置
	missing := filepath.Join(dir, "new", "config.json")
	createdCfg, created, err := LoadOrCreateConfig(missing)
	if err != nil || !created || len(createdCfg.Upstreams) != 0 {
		t.Fatalf("create default wrong: %v created=%v", err, created)
	}
	// 损坏 JSON
	_ = os.WriteFile(file, []byte("{ broken json"), 0o600)
	if _, _, err := LoadOrCreateConfig(file); err == nil || !strings.Contains(err.Error(), "不是有效 JSON") {
		t.Fatalf("expected JSON error, got %v", err)
	}
	// 校验失败
	_ = os.WriteFile(file, []byte(`{"models":[{"name":"x","upstreams":["missing"]}]}`), 0o600)
	if _, _, err := LoadOrCreateConfig(file); err == nil || !strings.Contains(err.Error(), "配置文件校验失败") {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestParseConfigJSONAndDefaults(t *testing.T) {
	cfg, err := ParseConfigJSON([]byte(`{}`))
	if err != nil {
		t.Fatalf("empty object should be valid: %v", err)
	}
	if !reflect.DeepEqual(cfg.Listeners, []ListenerConfig{}) || len(cfg.Models) != 0 {
		t.Fatalf("empty config slices not non-nil: %+v", cfg)
	}
	out, _ := json.Marshal(cfg)
	if !strings.Contains(string(out), `"listeners":[]`) || !strings.Contains(string(out), `"datasources":[]`) {
		t.Fatalf("marshaled empty config should have [] not null: %s", out)
	}
	if _, err := ParseConfigJSON([]byte(`[]`)); err == nil || !strings.Contains(err.Error(), "根节点") {
		t.Fatalf("root array should error, got %v", err)
	}
}

func TestLowPriorityIpsConfigGo(t *testing.T) {
	cfg := mustNormalize(t, fullValidRaw())
	if !cfg.LowPriorityIps.Enabled || len(cfg.LowPriorityIps.Rules) != 0 {
		t.Fatalf("lowPriorityIps defaults wrong: %+v", cfg.LowPriorityIps)
	}
	raw := fullValidRaw()
	raw["lowPriorityIps"] = map[string]any{
		"enabled": false,
		"rules":   []any{"10.0.0.0/8", " 172.16.*.* ", "10.0.0.0/8"},
	}
	cfg2, err := NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize lowPriorityIps: %v", err)
	}
	if cfg2.LowPriorityIps.Enabled {
		t.Fatalf("enabled should be false")
	}
	if !reflect.DeepEqual(cfg2.LowPriorityIps.Rules, []string{"10.0.0.0/8", "172.16.*.*"}) {
		t.Fatalf("rules normalized wrong: %v", cfg2.LowPriorityIps.Rules)
	}

	bad := fullValidRaw()
	bad["lowPriorityIps"] = map[string]any{"rules": []any{"not-an-ip"}}
	if _, err := NormalizeConfig(bad); err == nil || !strings.Contains(err.Error(), "IP 低优先级规则无效") {
		t.Fatalf("invalid lowPriorityIps rule should fail, got %v", err)
	}
	tooMany := fullValidRaw()
	rules := make([]any, 1001)
	for i := range rules {
		rules[i] = fmt.Sprintf("10.0.%d.%d", (i/256)%256, i%256)
	}
	tooMany["lowPriorityIps"] = map[string]any{"rules": rules}
	if _, err := NormalizeConfig(tooMany); err == nil || !strings.Contains(err.Error(), "低优先级规则最多 1000 条") {
		t.Fatalf("too many lowPriorityIps rules should fail, got %v", err)
	}
}

func TestUpstreamCustomHeadersHostSniGo(t *testing.T) {
	raw := fullValidRaw()
	raw["upstreams"].([]any)[0].(map[string]any)["baseUrl"] = "https://llm.internal.example/v1/infers/abc"
	raw["upstreams"].([]any)[0].(map[string]any)["headers"] = map[string]any{"X-Upstream-Token": "code-1", "X-Custom": ""}
	raw["upstreams"].([]any)[0].(map[string]any)["hostHeader"] = "llm.internal.example"
	raw["upstreams"].([]any)[0].(map[string]any)["sni"] = "llm.internal.example"
	raw["upstreams"].([]any)[0].(map[string]any)["tlsInsecureSkipVerify"] = true
	raw["upstreams"].([]any)[0].(map[string]any)["tlsMaxVersion"] = "TLSv1.2"
	cfg, err := NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize upstream custom fields: %v", err)
	}
	u := cfg.Upstreams[0]
	if u.BaseURL != "https://llm.internal.example/v1/infers/abc" || u.Headers["X-Upstream-Token"] != "code-1" || u.Headers["X-Custom"] != "" ||
		u.HostHeader != "llm.internal.example" || u.SNI != "llm.internal.example" ||
		!u.TLSInsecureSkipVerify || u.TLSMaxVersion != "1.2" {
		t.Fatalf("custom fields normalized wrong: %+v", u)
	}
	legacy, err := NormalizeConfig(fullValidRaw())
	if err != nil {
		t.Fatalf("legacy normalize: %v", err)
	}
	if len(legacy.Upstreams[0].Headers) != 0 || legacy.Upstreams[0].HostHeader != "" || legacy.Upstreams[0].SNI != "" ||
		legacy.Upstreams[0].TLSInsecureSkipVerify || legacy.Upstreams[0].TLSMaxVersion != "" {
		t.Fatalf("legacy defaults wrong: %+v", legacy.Upstreams[0])
	}
	badHeader := fullValidRaw()
	badHeader["upstreams"].([]any)[0].(map[string]any)["headers"] = map[string]any{"Bad Header": "x"}
	if _, err := NormalizeConfig(badHeader); err == nil || !strings.Contains(err.Error(), "自定义请求头名称无效") {
		t.Fatalf("bad header name should fail: %v", err)
	}
	badVal := fullValidRaw()
	badVal["upstreams"].([]any)[0].(map[string]any)["headers"] = map[string]any{"X-Test": "bad\r\nvalue"}
	if _, err := NormalizeConfig(badVal); err == nil || !strings.Contains(err.Error(), "的值无效") {
		t.Fatalf("bad header value should fail: %v", err)
	}
	badSni := fullValidRaw()
	badSni["upstreams"].([]any)[0].(map[string]any)["sni"] = "bad sni/value"
	if _, err := NormalizeConfig(badSni); err == nil || !strings.Contains(err.Error(), "TLS SNI无效") {
		t.Fatalf("bad sni should fail: %v", err)
	}
	badHost := fullValidRaw()
	badHost["upstreams"].([]any)[0].(map[string]any)["hostHeader"] = "bad host"
	if _, err := NormalizeConfig(badHost); err == nil || !strings.Contains(err.Error(), "Host/VHost 头无效") {
		t.Fatalf("bad hostHeader should fail: %v", err)
	}
	badTLS := fullValidRaw()
	badTLS["upstreams"].([]any)[0].(map[string]any)["tlsMaxVersion"] = "1.1"
	if _, err := NormalizeConfig(badTLS); err == nil || !strings.Contains(err.Error(), "tlsMaxVersion 无效") {
		t.Fatalf("bad tlsMaxVersion should fail: %v", err)
	}
}
