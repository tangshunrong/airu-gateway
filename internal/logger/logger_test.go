package logger

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoggerRecordsAndQuery(t *testing.T) {
	l := New()
	l.Configure(1000, false, 60, 5)
	rec := l.Route(RouteInfo{
		TraceID: "t1", IP: "203.0.113.9", Model: "m1", UpstreamID: "u1", UpstreamName: "U1",
		ReqTokens: 12, Score: 0.3, Reason: "only", Attempt: 1, MaxAttempts: 2,
	})
	if rec.ID != 1 || rec.Type != "route" || rec.Level != "info" || !strings.Contains(rec.Text, "ip") && rec.GetString("ip") != "203.0.113.9" {
		t.Fatalf("route record wrong: %+v", rec)
	}
	raw, _ := json.Marshal(rec)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m["ip"] != "203.0.113.9" || m["model"] != "m1" || m["score"].(float64) != 0.3 || m["traceId"] != "t1" {
		t.Fatalf("route json wrong: %s", raw)
	}
	doneRec := l.Done(DoneInfo{
		TraceID: "t1", IP: "203.0.113.9", Model: "m1", UpstreamID: "u1", UpstreamName: "U1",
		Status: 200, TtftMs: func() *float64 { v := 12.4; return &v }(), TotalMs: 30.2,
		Stream: true, ReqTokens: 12, Attempt: 1, Retries: 0,
	})
	rawDone, _ := json.Marshal(doneRec)
	var md map[string]any
	_ = json.Unmarshal(rawDone, &md)
	if md["status"].(float64) != 200 || md["ttftMs"].(float64) != 12 || md["totalMs"].(float64) != 30 || md["ip"] != "203.0.113.9" || md["stream"] != true {
		t.Fatalf("done json wrong: %s", rawDone)
	}
	// 503 retry log + proxy log
	_ = l.Retry(RetryInfo{TraceID: "t1", IP: "203.0.113.9", Model: "m1", UpstreamID: "uc", UpstreamName: "C", Attempt: 1, MaxAttempts: 2, Message: "HTTP 503"})
	_ = l.Proxy("warn", "测试代理日志", map[string]any{"ip": "198.51.100.2"})
	_ = l.System("info", "系统事件", nil)
	_ = l.Collector("warn", "采集事件")

	res := l.Query(QueryOptions{Type: "route", Model: "m1", Q: "m1"})
	if len(res.Logs) != 1 || res.Logs[0].ID != 1 || res.LastID != 6 {
		t.Fatalf("query type/model wrong: %+v", res)
	}
	if got := l.Query(QueryOptions{Level: "warn"}); len(got.Logs) != 3 {
		t.Fatalf("level filter wrong: %+v", got.Logs)
	}
	if got := l.Query(QueryOptions{UpstreamID: "uc"}); len(got.Logs) != 1 {
		t.Fatalf("upstream filter wrong: %+v", got.Logs)
	}
	since := int64(4)
	if got := l.Query(QueryOptions{SinceID: &since}); len(got.Logs) != 2 {
		t.Fatalf("sinceId filter wrong: got %d", len(got.Logs))
	}
	if got := l.Query(QueryOptions{Limit: 1}); len(got.Logs) != 1 || got.Logs[0].Type != "collector" {
		t.Fatalf("limit should keep latest: %+v", got.Logs)
	}
	// ring buffer capacity 最小 100，现有 6 条应保留
	l.Configure(100, false, 60, 5)
	if len(l.Query(QueryOptions{Limit: 5000}).Logs) != 6 {
		t.Fatalf("entries should remain, got %d", len(l.Query(QueryOptions{Limit: 5000}).Logs))
	}
	l.Stop()
}

func TestFmtDurationAndJSONText(t *testing.T) {
	v := 12.6
	if FmtDuration(&v) != "13ms" {
		t.Fatalf("FmtDuration ms wrong: %s", FmtDuration(&v))
	}
	v2 := 1234.0
	if FmtDuration(&v2) != "1.23s" {
		t.Fatalf("FmtDuration s wrong: %s", FmtDuration(&v2))
	}
	if FmtDuration(nil) != "-" {
		t.Fatalf("FmtDuration nil wrong")
	}
}

func TestLoggerJSONLevelAndAccessFileGo(t *testing.T) {
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	accessPath := filepath.Join(t.TempDir(), "access.jsonl")
	l := New()
	if err := l.ConfigureOutput(OutputOptions{Format: "json", Level: "warn", AccessLog: false, AccessFile: accessPath}); err != nil {
		t.Fatalf("configure output: %v", err)
	}
	l.Info("info-hidden")
	l.Done(DoneInfo{TraceID: "t1", IP: "203.0.113.1", Model: "m1", UpstreamID: "u1", UpstreamName: "U1", Status: 200, TotalMs: 12, Attempt: 1})
	l.Warn("warn-visible")
	_ = w.Close()
	os.Stdout = oldStdout
	out, _ := io.ReadAll(r)
	_ = r.Close()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected only warn line on stdout, got %q", string(out))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil || rec["text"] != "warn-visible" || rec["level"] != "warn" {
		t.Fatalf("stdout JSON wrong: %v %q", err, lines[0])
	}
	// access record suppressed from main ring but written to access file
	all := l.Query(QueryOptions{Limit: 100})
	if len(all.Logs) != 1 || all.Logs[0].Text != "warn-visible" {
		t.Fatalf("main ring should contain only warn-visible: %+v", all.Logs)
	}
	af, err := os.ReadFile(accessPath)
	if err != nil {
		t.Fatalf("read access file: %v", err)
	}
	if !strings.Contains(string(af), `"type":"done"`) || !strings.Contains(string(af), `"status":200`) || strings.Contains(string(af), "warn-visible") {
		t.Fatalf("access file wrong: %s", af)
	}
	l.Stop()
}
