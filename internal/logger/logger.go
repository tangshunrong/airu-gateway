package logger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

var Levels = []string{"debug", "info", "warn", "error"}

var ReasonText = map[string]string{
	"only":                    "唯一可用实例",
	"score":                   "负载评分最低",
	"affinity":                "会话亲和",
	"long-context":            "长上下文→最低 KV Cache",
	"long-context-overloaded": "全部过载→长上下文最低 KV Cache",
	"long-context-cooling":    "全部冷却→长上下文最低 KV Cache",
	"overloaded":              "全部过载→最低分兜底",
	"all-cooling":             "全部冷却→最低分兜底",
	"prefix-cache":            "前缀缓存复用",
}

func FmtDuration(ms *float64) string {
	if ms == nil {
		return "-"
	}
	n := *ms
	if n < 0 {
		n = 0
	}
	if n < 1000 {
		return fmt.Sprintf("%dms", int(n+0.5))
	}
	if n < 10000 {
		return fmt.Sprintf("%.2fs", n/1000)
	}
	return fmt.Sprintf("%.1fs", n/1000)
}

func reasonText(reason string) string {
	if t, ok := ReasonText[reason]; ok {
		return t
	}
	if reason == "" {
		return "-"
	}
	return reason
}

// Record 一条日志；Extra 中放结构化字段，序列化时保持稳定的 JSON 形状。
type Record struct {
	ID    int64
	Ts    int64
	Level string
	Type  string
	Text  string
	Extra map[string]any
}

func (r Record) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(r.Extra)+5)
	for k, v := range r.Extra {
		m[k] = v
	}
	m["id"] = r.ID
	m["ts"] = r.Ts
	m["level"] = r.Level
	m["type"] = r.Type
	m["text"] = r.Text
	return json.Marshal(m)
}

func (r Record) IP() string {
	if r.Extra == nil {
		return ""
	}
	if v, ok := r.Extra["ip"].(string); ok {
		return v
	}
	return ""
}

func (r Record) GetString(key string) string {
	if r.Extra == nil {
		return ""
	}
	if v, ok := r.Extra[key].(string); ok {
		return v
	}
	return ""
}

type subscriber struct {
	ch   chan []Record
	done chan struct{}
}

// OutputOptions configures console format, minimum level and access-log separation.
type OutputOptions struct {
	Format     string // text | json
	Level      string // debug | info | warn | error
	AccessLog  bool   // emit request/access records to the main ring/console/SSE
	AccessFile string // optional path for JSONL access-log file (rotated at 50MB)
}

const accessFileMaxBytes = 50 * 1024 * 1024

type Logger struct {
	mu               sync.Mutex
	capacity         int
	Stdout           bool
	FlushIntervalMs  int
	MaxStreamClients int
	entries          []Record
	nextID           int64
	subscribers      map[*subscriber]bool
	stopCh           chan struct{}
	stopped          bool
	stdoutBroken     bool
	format           string
	level            string
	accessLog        bool
	accessPath       string
	accessFile       *os.File
	accessBytes      int64
}

func New() *Logger {
	l := &Logger{
		capacity: 3000, Stdout: true, FlushIntervalMs: 200, MaxStreamClients: 20,
		subscribers: map[*subscriber]bool{}, stopCh: make(chan struct{}), nextID: 1,
		format: "text", level: "info", accessLog: true,
	}
	return l
}

func levelRank(level string) int {
	switch level {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn":
		return 2
	case "error":
		return 3
	default:
		return 1
	}
}

// ConfigureOutput applies structured console output options and optional access-log file separation.
func (l *Logger) ConfigureOutput(opts OutputOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format != "json" {
		format = "text"
	}
	level := strings.ToLower(strings.TrimSpace(opts.Level))
	if _, ok := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}[level]; !ok {
		level = "info"
	}
	l.format = format
	l.level = level
	l.accessLog = opts.AccessLog
	path := strings.TrimSpace(opts.AccessFile)
	if path != l.accessPath {
		if l.accessFile != nil {
			_ = l.accessFile.Close()
			l.accessFile = nil
		}
		l.accessPath = path
		l.accessBytes = 0
		if path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			if st, err := f.Stat(); err == nil {
				l.accessBytes = st.Size()
			}
			l.accessFile = f
		}
	}
	return nil
}

func (l *Logger) writeAccessLocked(rec Record) {
	if l.accessFile == nil || l.accessPath == "" {
		return
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')
	// Rotate before writing when the file would exceed the size cap.
	if l.accessBytes > 0 && l.accessBytes+int64(len(line)) > accessFileMaxBytes {
		_ = l.accessFile.Close()
		_ = os.Remove(l.accessPath + ".1")
		_ = os.Rename(l.accessPath, l.accessPath+".1")
		f, err := os.OpenFile(l.accessPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			l.accessFile = nil
			return
		}
		l.accessFile = f
		l.accessBytes = 0
	}
	n, err := l.accessFile.Write(line)
	if err == nil {
		l.accessBytes += int64(n)
	}
}

func (l *Logger) Configure(ringSize float64, stdout bool, flushIntervalMs float64, maxStreamClients float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ringSize > 0 {
		l.capacity = int(ringSize)
		if l.capacity < 100 {
			l.capacity = 100
		}
		if len(l.entries) > l.capacity {
			l.entries = l.entries[len(l.entries)-l.capacity:]
		}
	}
	l.Stdout = stdout
	if flushIntervalMs > 0 {
		l.FlushIntervalMs = int(flushIntervalMs)
		if l.FlushIntervalMs < 50 {
			l.FlushIntervalMs = 50
		}
	}
	if maxStreamClients > 0 {
		l.MaxStreamClients = int(maxStreamClients)
		if l.MaxStreamClients < 1 {
			l.MaxStreamClients = 1
		}
	}
}

func (l *Logger) writeConsole(r Record) {
	if !l.Stdout || l.stdoutBroken {
		return
	}
	var line string
	if l.format == "json" {
		b, err := json.Marshal(r)
		if err != nil {
			return
		}
		line = string(b) + "\n"
	} else {
		ipPart := ""
		if ip := r.IP(); ip != "" {
			ipPart = " [" + ip + "]"
		}
		line = "[" + util.FormatLocalTime(r.Ts) + "]" + ipPart + " " + r.Text + "\n"
	}
	if _, err := os.Stdout.WriteString(line); err != nil {
		l.stdoutBroken = true
	}
}

func (l *Logger) push(record Record) Record {
	now := time.Now().UnixMilli()
	lvl := record.Level
	if lvl != "info" && lvl != "warn" && lvl != "error" {
		lvl = "info"
	}
	typ := record.Type
	if typ == "" {
		typ = "system"
	}
	extra := map[string]any{}
	for k, v := range record.Extra {
		extra[k] = v
	}
	rec := Record{Ts: now, Level: lvl, Type: typ, Text: record.Text, Extra: extra}
	isAccess := typ == "route" || typ == "done" || typ == "retry"

	l.mu.Lock()
	if levelRank(lvl) < levelRank(l.level) {
		if isAccess {
			l.writeAccessLocked(rec)
		}
		l.mu.Unlock()
		return rec
	}
	rec.ID = l.nextID
	l.nextID++
	if isAccess {
		l.writeAccessLocked(rec)
	}
	if isAccess && !l.accessLog {
		l.mu.Unlock()
		return rec
	}
	l.entries = append(l.entries, rec)
	if len(l.entries) > l.capacity {
		l.entries = l.entries[len(l.entries)-l.capacity:]
	}
	if l.Stdout {
		l.writeConsole(rec)
	}
	subs := make([]*subscriber, 0, len(l.subscribers))
	for s := range l.subscribers {
		subs = append(subs, s)
	}
	l.mu.Unlock()

	for _, s := range subs {
		select {
		case s.ch <- []Record{rec}:
		default: // 慢客户端：队列满直接跳帧
		}
	}
	return rec
}

// ---------------- 结构化日志方法 ----------------

type RouteInfo struct {
	TraceID      string
	IP           string
	Model        string
	UpstreamID   string
	UpstreamName string
	ReqTokens    int
	Score        float64
	Reason       string
	LongContext  bool
	Attempt      int
	MaxAttempts  int
	Stream       bool
	Overloaded   bool
	Affinity     bool
	VIP          bool
	LowPriority  bool
}

func (l *Logger) Route(info RouteInfo) Record {
	text := fmt.Sprintf("[路由] [%s] model=%s tokens≈%d → %s(%s) score=%.3f 依据=%s 尝试=%d/%d",
		info.TraceID, info.Model, info.ReqTokens, info.UpstreamName, info.UpstreamID,
		info.Score, reasonText(info.Reason), info.Attempt, info.MaxAttempts)
	if info.LongContext {
		text += " 长上下文=是"
	}
	if info.Affinity {
		text += " 会话亲和=是"
	}
	if info.VIP {
		text += " VIP=是"
	}
	if info.LowPriority {
		text += " 低优先级=是"
	}
	if info.Overloaded {
		text += " [上游已过载]"
	}
	if info.Stream {
		text += " stream=yes"
	}
	return l.push(Record{
		Level: "info", Type: "route", Text: text,
		Extra: map[string]any{
			"traceId": info.TraceID, "model": info.Model, "upstreamId": info.UpstreamID,
			"upstreamName": info.UpstreamName, "reqTokens": info.ReqTokens, "ip": info.IP,
			"score": util.Round(info.Score, 4), "reason": info.Reason,
			"longContext": info.LongContext, "attempt": info.Attempt,
			"stream": info.Stream, "overloaded": info.Overloaded, "affinity": info.Affinity, "vip": info.VIP, "lowPriority": info.LowPriority,
		},
	})
}

type RetryInfo struct {
	TraceID      string
	IP           string
	Model        string
	UpstreamID   string
	UpstreamName string
	Attempt      int
	MaxAttempts  int
	Message      string
}

func (l *Logger) Retry(info RetryInfo) Record {
	text := fmt.Sprintf("[重试] [%s] model=%s 上游「%s」调用失败（%s），切换到其他实例重试（第 %d/%d 次尝试失败）",
		info.TraceID, info.Model, info.UpstreamName, info.Message, info.Attempt, info.MaxAttempts)
	return l.push(Record{
		Level: "warn", Type: "retry", Text: text,
		Extra: map[string]any{
			"traceId": info.TraceID, "model": info.Model, "upstreamId": info.UpstreamID,
			"upstreamName": info.UpstreamName, "attempt": info.Attempt, "message": info.Message,
			"ip": info.IP,
		},
	})
}

type DoneInfo struct {
	TraceID       string
	IP            string
	Model         string
	UpstreamID    string
	UpstreamName  string
	Status        int
	TtftMs        *float64
	TotalMs       float64
	Stream        bool
	ReqTokens     int
	Attempt       int
	Retries       int
	ClientAborted bool
	UpstreamError bool
	Error         string
}

func (l *Logger) Done(info DoneInfo) Record {
	aborted := info.ClientAborted
	isErr := !aborted && (info.UpstreamError || info.Status >= 500 || info.Status == 0)
	level := "info"
	if aborted {
		level = "warn"
	} else if isErr {
		level = "error"
	} else if info.Status >= 400 {
		level = "warn"
	}
	totalPtr := info.TotalMs
	var text string
	if aborted {
		text = fmt.Sprintf("[中断] [%s] model=%s → %s 客户端提前断开 status=499 total=%s attempts=%d tokens≈%d",
			info.TraceID, info.Model, info.UpstreamName, FmtDuration(&totalPtr), info.Attempt, info.ReqTokens)
	} else if isErr && info.Status == 0 {
		errText := info.Error
		if errText == "" {
			errText = "未知错误"
		}
		text = fmt.Sprintf("[失败] [%s] model=%s → %s 上游异常：%s total=%s attempts=%d",
			info.TraceID, info.Model, info.UpstreamName, errText, FmtDuration(&totalPtr), info.Attempt)
	} else {
		tag := "完成"
		if isErr {
			tag = "失败"
		} else if info.Status >= 400 {
			tag = "异常"
		}
		streamText := "no"
		if info.Stream {
			streamText = "yes"
		}
		text = fmt.Sprintf("[%s] [%s] model=%s → %s status=%d ttft=%s total=%s stream=%s attempts=%d",
			tag, info.TraceID, info.Model, info.UpstreamName, info.Status,
			FmtDuration(info.TtftMs), FmtDuration(&totalPtr), streamText, info.Attempt)
		if info.Retries > 0 {
			text += fmt.Sprintf(" retries=%d", info.Retries)
		}
		text += fmt.Sprintf(" tokens≈%d", info.ReqTokens)
		if info.Error != "" {
			text += " error=" + info.Error
		}
	}
	var ttftVal any
	if info.TtftMs != nil {
		ttftVal = int64(*info.TtftMs + 0.5)
	}
	extra := map[string]any{
		"traceId": info.TraceID, "model": info.Model, "upstreamId": info.UpstreamID,
		"upstreamName": info.UpstreamName, "ip": info.IP, "status": info.Status,
		"ttftMs": ttftVal, "totalMs": int64(info.TotalMs + 0.5), "stream": info.Stream,
		"reqTokens": info.ReqTokens, "attempt": info.Attempt, "retries": info.Retries,
		"clientAborted": aborted, "upstreamError": info.UpstreamError, "error": info.Error,
	}
	return l.push(Record{Level: level, Type: "done", Text: text, Extra: extra})
}

func (l *Logger) System(level, msg string, extra map[string]any) Record {
	e := map[string]any{"message": msg}
	for k, v := range extra {
		e[k] = v
	}
	typ := "system"
	if t, ok := e["type"].(string); ok && t != "" {
		typ = t
	}
	return l.push(Record{Level: level, Type: typ, Text: msg, Extra: e})
}

func (l *Logger) Info(msg string, extra ...map[string]any) Record {
	return l.System("info", msg, firstExtra(extra))
}
func (l *Logger) Warn(msg string, extra ...map[string]any) Record {
	return l.System("warn", msg, firstExtra(extra))
}
func (l *Logger) Error(msg string, extra ...map[string]any) Record {
	return l.System("error", msg, firstExtra(extra))
}
func (l *Logger) Config(msg string, extra ...map[string]any) Record {
	return l.System("info", msg, withType("config", firstExtra(extra)))
}
func (l *Logger) Collector(level, msg string) Record {
	return l.System(level, msg, withType("collector", nil))
}
func (l *Logger) Watchdog(level, msg string) Record {
	return l.System(level, msg, withType("watchdog", nil))
}
func (l *Logger) Proxy(level, msg string, extra ...map[string]any) Record {
	return l.System(level, msg, withType("proxy", firstExtra(extra)))
}
func (l *Logger) Admin(msg string, extra ...map[string]any) Record {
	return l.System("info", msg, withType("admin", firstExtra(extra)))
}

func firstExtra(list []map[string]any) map[string]any {
	if len(list) > 0 {
		return list[0]
	}
	return nil
}

func withType(typ string, extra map[string]any) map[string]any {
	e := map[string]any{"type": typ}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

// ---------------- 查询 & 实时推送 ----------------

type QueryOptions struct {
	Limit      int
	Level      string
	Type       string
	Model      string
	UpstreamID string
	Q          string
	SinceID    *int64
}

type QueryResult struct {
	Logs   []Record `json:"logs"`
	LastID int64    `json:"lastId"`
}

func (l *Logger) Query(opts QueryOptions) QueryResult {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.entries
	if opts.SinceID != nil {
		filtered := make([]Record, 0, len(list))
		for _, e := range list {
			if e.ID > *opts.SinceID {
				filtered = append(filtered, e)
			}
		}
		list = filtered
	}
	if opts.Level != "" {
		filtered := make([]Record, 0, len(list))
		for _, e := range list {
			if e.Level == opts.Level {
				filtered = append(filtered, e)
			}
		}
		list = filtered
	}
	if opts.Type != "" {
		filtered := make([]Record, 0, len(list))
		for _, e := range list {
			if e.Type == opts.Type {
				filtered = append(filtered, e)
			}
		}
		list = filtered
	}
	if opts.Model != "" {
		filtered := make([]Record, 0, len(list))
		for _, e := range list {
			if e.GetString("model") == opts.Model {
				filtered = append(filtered, e)
			}
		}
		list = filtered
	}
	if opts.UpstreamID != "" {
		filtered := make([]Record, 0, len(list))
		for _, e := range list {
			if e.GetString("upstreamId") == opts.UpstreamID {
				filtered = append(filtered, e)
			}
		}
		list = filtered
	}
	if opts.Q != "" {
		needle := strings.ToLower(opts.Q)
		filtered := make([]Record, 0, len(list))
		for _, e := range list {
			if strings.Contains(strings.ToLower(e.Text), needle) {
				filtered = append(filtered, e)
			}
		}
		list = filtered
	}
	n := opts.Limit
	if n <= 0 {
		n = 200
	}
	if n > 5000 {
		n = 5000
	}
	if n < 1 {
		n = 1
	}
	if len(list) > n {
		list = list[len(list)-n:]
	}
	out := make([]Record, len(list))
	copy(out, list)
	return QueryResult{Logs: out, LastID: l.nextID - 1}
}

func (l *Logger) CanSubscribe() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.subscribers) < l.MaxStreamClients
}

// Subscribe SSE 实时日志推送；阻塞直到客户端断开。
func (l *Logger) Subscribe(w http.ResponseWriter, r *http.Request, initial int) {
	flusher, _ := w.(http.Flusher)
	sub := &subscriber{ch: make(chan []Record, 256), done: make(chan struct{})}
	l.mu.Lock()
	if len(l.subscribers) >= l.MaxStreamClients {
		l.mu.Unlock()
		http.Error(w, "too many subscribers", http.StatusServiceUnavailable)
		return
	}
	initialLogs := make([]Record, 0)
	if initial > 0 {
		start := len(l.entries) - initial
		if start < 0 {
			start = 0
		}
		initialLogs = append(initialLogs, l.entries[start:]...)
	}
	l.subscribers[sub] = true
	flushMs := l.FlushIntervalMs
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.subscribers, sub)
		l.mu.Unlock()
	}()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	writeLogs := func(logs []Record) bool {
		if len(logs) == 0 {
			return true
		}
		data, err := json.Marshal(logs)
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "event: logs\ndata: %s\n\n", data); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	if !writeLogs(initialLogs) {
		return
	}
	if flushMs < 50 {
		flushMs = 50
	}
	batchTicker := time.NewTicker(time.Duration(flushMs) * time.Millisecond)
	defer batchTicker.Stop()
	pingTicker := time.NewTicker(15 * time.Second)
	defer pingTicker.Stop()
	pending := make([]Record, 0, 64)
	flush := func() bool {
		if len(pending) == 0 {
			return true
		}
		batch := make([]Record, len(pending))
		copy(batch, pending)
		pending = pending[:0]
		return writeLogs(batch)
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-l.stopCh:
			return
		case logs := <-sub.ch:
			for _, rec := range logs {
				pending = append(pending, rec)
				if len(pending) >= 200 {
					if !flush() {
						return
					}
				}
			}
		case <-batchTicker.C:
			if !flush() {
				return
			}
		case <-pingTicker.C:
			if !flush() {
				return
			}
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (l *Logger) Stop() {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.stopped = true
	if l.accessFile != nil {
		_ = l.accessFile.Close()
		l.accessFile = nil
	}
	close(l.stopCh)
	for s := range l.subscribers {
		select {
		case <-s.done:
		default:
			close(s.done)
		}
		delete(l.subscribers, s)
	}
	l.mu.Unlock()
}
