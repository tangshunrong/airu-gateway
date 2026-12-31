package app

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/stats"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

type ReportError struct {
	Status  int
	Code    string
	Message string
}

func (e *ReportError) Error() string { return e.Message }

type SessionMeta struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Note          string `json:"note"`
	Status        string `json:"status"`
	StartAt       int64  `json:"startAt"`
	EndAt         *int64 `json:"endAt"`
	CreatedAt     int64  `json:"createdAt"`
	Auto          bool   `json:"auto"`
	AutoStopAt    int64  `json:"autoStopAt"`
	Trigger       string `json:"trigger"`
	AutoKey       string `json:"autoKey,omitempty"`
	StoppedReason string `json:"stoppedReason"`
	SampleCount   int64  `json:"sampleCount"`
}

type reportIndexFile struct {
	Version  int           `json:"version"`
	SavedAt  int64         `json:"savedAt"`
	ActiveID string        `json:"activeId"`
	Sessions []SessionMeta `json:"sessions"`
}

type reportHistoryFile struct {
	Version int     `json:"version"`
	SavedAt int64   `json:"savedAt"`
	Buckets []Point `json:"buckets"`
}

type prevRateLimitState struct {
	rejected       int64
	scopes         map[string]int64
	enabled        bool
	activeRequests int64
	activeKeys     int64
	windowRequests int64
	windowTokens   int64
}

type prevUpstreamCounter struct {
	attempts int64
	errors   int64
	tokens   int64
}

type ReportRecorder struct {
	g *Gateway

	mu                sync.Mutex
	cfg               config.ReportConfig
	dir               string
	indexPath         string
	historyPath       string
	sessions          []SessionMeta
	activeID          string
	activeSamples     []Point
	history           []Point
	currentBucket     *Point
	prevCounters      stats.CountersSnapshot
	prevCountersSet   bool
	prevRL            prevRateLimitState
	prevRLSet         bool
	prevUpstreams     map[string]prevUpstreamCounter
	timerStop         chan struct{}
	lastSampleAt      int64
	lastHistorySaveAt int64
	historyDirty      bool
	dismissedAuto     map[string]bool
	started           bool
	closed            bool
	tickBusy          bool
	lastAppendErrAt   int64
	dist              *DistributedStore
	nodeKeyStr        string
	lastSharedIndexAt int64
}

// SetDistributed enables Redis-backed shared report index/session/history storage across replicas.
func (r *ReportRecorder) SetDistributed(ds *DistributedStore) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.dist = ds
	r.nodeKeyStr = ""
	r.mu.Unlock()
}

func (r *ReportRecorder) nodeKey() string {
	if r.nodeKeyStr != "" {
		return r.nodeKeyStr
	}
	host, _ := os.Hostname()
	seed := fmt.Sprintf("%s|%d|%s", host, func() int {
		if r.g != nil {
			return r.g.Port
		}
		return 0
	}(), func() string {
		if r.g != nil {
			return r.g.DataDir
		}
		return ""
	}())
	sum := sha256.Sum256([]byte(seed))
	r.nodeKeyStr = hex.EncodeToString(sum[:8])
	return r.nodeKeyStr
}

func (r *ReportRecorder) sharedPut(name string, data []byte) {
	if r == nil || r.dist == nil || r.dist.Redis() == nil {
		return
	}
	_ = r.dist.SetBytes("report:"+name, data, 0)
}

func (r *ReportRecorder) sharedGet(name string) ([]byte, bool) {
	if r == nil || r.dist == nil || r.dist.Redis() == nil {
		return nil, false
	}
	b, ok, err := r.dist.GetBytes("report:" + name)
	if err != nil || !ok || len(b) == 0 {
		return nil, false
	}
	return b, true
}

func (r *ReportRecorder) sharedDel(name string) {
	if r == nil || r.dist == nil || r.dist.Redis() == nil {
		return
	}
	_ = r.dist.Del("report:" + name)
}

// refreshSharedLocked merges a newer shared report index from Redis into local state (caller holds r.mu).
func (r *ReportRecorder) refreshSharedLocked() {
	if r == nil || r.dist == nil || r.dist.Redis() == nil {
		return
	}
	data, ok := r.sharedGet("index")
	if !ok {
		return
	}
	var idx reportIndexFile
	if json.Unmarshal(data, &idx) != nil || idx.SavedAt <= r.lastSharedIndexAt {
		return
	}
	r.lastSharedIndexAt = idx.SavedAt
	activeMeta := (*SessionMeta)(nil)
	activeID := r.activeID
	if activeID != "" {
		if i := r.activeIndexLocked(); i >= 0 {
			cp := r.sessions[i]
			activeMeta = &cp
		}
	}
	merged := make([]SessionMeta, 0, len(idx.Sessions)+1)
	seen := map[string]bool{}
	for _, m := range idx.Sessions {
		if !sessionIDPattern.MatchString(m.ID) || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		if activeMeta != nil && m.ID == activeMeta.ID {
			m = *activeMeta
		} else if m.Status == "recording" {
			m.Status = "completed"
		}
		merged = append(merged, m)
	}
	if activeMeta != nil && !seen[activeMeta.ID] {
		merged = append(merged, *activeMeta)
	}
	r.sessions = merged
	if activeID != "" {
		found := false
		for i := range r.sessions {
			if r.sessions[i].ID == activeID {
				found = true
				break
			}
		}
		if !found {
			r.activeID = ""
		}
	}
}

func (r *ReportRecorder) historyRemotePointsLocked() []Point {
	if r == nil || r.dist == nil || r.dist.Redis() == nil {
		return nil
	}
	rc := r.dist.Redis()
	nodes, err := rc.SMembers(r.dist.Key("report", "history", "nodes"))
	if err != nil {
		return nil
	}
	own := r.nodeKey()
	out := make([]Point, 0)
	for _, nb := range nodes {
		n := string(nb)
		if n == "" || n == own {
			continue
		}
		data, ok := r.sharedGet("history:" + n)
		if !ok {
			continue
		}
		var hf reportHistoryFile
		if json.Unmarshal(data, &hf) != nil {
			continue
		}
		for i := range hf.Buckets {
			b := hf.Buckets[i]
			if b.T != 0 && b.Samples > 0 {
				normalizePointMaps(&b)
				out = append(out, b)
			}
		}
	}
	return out
}

func NewReportRecorder(g *Gateway) *ReportRecorder {
	return &ReportRecorder{
		g: g, cfg: config.DefaultReport(), prevUpstreams: map[string]prevUpstreamCounter{},
		dismissedAuto: map[string]bool{}, sessions: []SessionMeta{}, activeSamples: []Point{}, history: []Point{},
	}
}

func (r *ReportRecorder) logf(level, text string) {
	if r == nil || r.g == nil || r.g.Logger == nil {
		return
	}
	switch level {
	case "admin":
		r.g.Logger.Admin(text)
	case "warn":
		r.g.Logger.Proxy("warn", text)
	default:
		r.g.Logger.Info(text)
	}
}

func (r *ReportRecorder) initPathsLocked() error {
	dataDir := r.g.DataDir
	if dataDir == "" {
		dataDir = "."
	}
	r.dir = filepath.Join(dataDir, "reports")
	r.indexPath = filepath.Join(r.dir, "index.json")
	r.historyPath = filepath.Join(r.dir, "history.json")
	return os.MkdirAll(r.dir, 0o755)
}

func (r *ReportRecorder) sessionPath(id string) string {
	return filepath.Join(r.dir, "session-"+id+".jsonl")
}

func (r *ReportRecorder) writeJSONAtomic(file string, obj any) error {
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := fmt.Sprintf("%s.tmp-%d-%d", file, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		_ = os.Remove(file)
		if err2 := os.Rename(tmp, file); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	if r.dist != nil && r.dist.Redis() != nil {
		switch file {
		case r.indexPath:
			r.sharedPut("index", data)
		case r.historyPath:
			key := r.nodeKey()
			r.sharedPut("history:"+key, data)
			_ = r.dist.Redis().SAdd(r.dist.Key("report", "history", "nodes"), key)
		}
	}
	return nil
}

func (r *ReportRecorder) saveIndexLocked() {
	if r.indexPath == "" {
		return
	}
	idx := reportIndexFile{Version: 1, SavedAt: time.Now().UnixMilli(), ActiveID: r.activeID, Sessions: r.sessions}
	_ = r.writeJSONAtomic(r.indexPath, idx)
}

func (r *ReportRecorder) saveHistoryLocked() {
	if r.historyPath == "" {
		return
	}
	h := reportHistoryFile{Version: 1, SavedAt: time.Now().UnixMilli(), Buckets: r.history}
	if err := r.writeJSONAtomic(r.historyPath, h); err == nil {
		r.historyDirty = false
		r.lastHistorySaveAt = time.Now().UnixMilli()
	}
}

func (r *ReportRecorder) activeIndexLocked() int {
	if r.activeID == "" {
		return -1
	}
	for i := range r.sessions {
		if r.sessions[i].ID == r.activeID {
			return i
		}
	}
	return -1
}

func (r *ReportRecorder) upstreamNames() map[string]string {
	out := map[string]string{}
	if r.g == nil {
		return out
	}
	cfg := r.g.Config()
	if cfg == nil {
		return out
	}
	for _, up := range cfg.Upstreams {
		name := up.Name
		if name == "" {
			name = up.ID
		}
		out[up.ID] = name
	}
	return out
}

func (r *ReportRecorder) cfgInt(v float64, def, min, max int64) int64 {
	if math.IsNaN(v) {
		return def
	}
	n := int64(v)
	if n < min {
		return min
	}
	if n > max {
		return max
	}
	return n
}

func (r *ReportRecorder) loadLocked() {
	now := time.Now().UnixMilli()
	r.sessions = []SessionMeta{}
	r.activeID = ""
	r.activeSamples = []Point{}
	r.history = []Point{}
	r.currentBucket = nil
	indexData, indexErr := os.ReadFile(r.indexPath)
	if indexErr != nil {
		if b, ok := r.sharedGet("index"); ok {
			indexData, indexErr = b, nil
		}
	}
	if data, err := indexData, indexErr; err == nil {
		var idx reportIndexFile
		if json.Unmarshal(data, &idx) == nil {
			for _, m := range idx.Sessions {
				if sessionIDPattern.MatchString(m.ID) {
					r.sessions = append(r.sessions, m)
				}
			}
			if idx.ActiveID != "" {
				for i := range r.sessions {
					if r.sessions[i].ID == idx.ActiveID && r.sessions[i].Status == "recording" {
						r.activeID = idx.ActiveID
					}
				}
			}
		}
	}
	for i := range r.sessions {
		if r.sessions[i].Status == "recording" && r.sessions[i].ID != r.activeID {
			r.sessions[i].Status = "completed"
		}
	}
	if idx := r.activeIndexLocked(); idx >= 0 {
		meta := &r.sessions[idx]
		p := r.sessionPath(meta.ID)
		if f, err := os.Open(p); err == nil {
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				var pt Point
				if json.Unmarshal([]byte(line), &pt) == nil {
					normalizePointMaps(&pt)
					r.activeSamples = append(r.activeSamples, pt)
				}
			}
			_ = f.Close()
		} else {
			_ = os.WriteFile(p, nil, 0o600)
		}
		meta.SampleCount = int64(len(r.activeSamples))
	}
	histData, histErr := os.ReadFile(r.historyPath)
	if histErr != nil {
		if b, ok := r.sharedGet("history:" + r.nodeKey()); ok {
			histData, histErr = b, nil
		}
	}
	if data, err := histData, histErr; err == nil {
		var hf reportHistoryFile
		if json.Unmarshal(data, &hf) == nil {
			for i := range hf.Buckets {
				b := hf.Buckets[i]
				if b.T != 0 && b.Samples > 0 {
					normalizePointMaps(&b)
					r.history = append(r.history, b)
				}
			}
		}
	}
	r.pruneHistoryLocked(now)
}

func (r *ReportRecorder) pruneHistoryLocked(now int64) {
	hours := r.cfg.HistoryHours
	if math.IsNaN(hours) || hours < 1 {
		hours = 24
	}
	cutoff := now - int64(hours*3600000) - HistoryBucketMs
	if len(r.history) == 0 {
		return
	}
	kept := r.history[:0]
	changed := false
	for _, b := range r.history {
		if b.T+HistoryBucketMs >= cutoff {
			kept = append(kept, b)
		} else {
			changed = true
		}
	}
	if changed {
		r.history = append([]Point(nil), kept...)
		r.historyDirty = true
	}
}

func numAny(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func boolAny(v any) bool {
	b, _ := v.(bool)
	return b
}

func snapshotUpstreamCounters(ov map[string]any) (map[string]prevUpstreamCounter, map[string]float64, map[string]any) {
	list, _ := ov["upstreams"].([]map[string]any)
	counters := map[string]prevUpstreamCounter{}
	scores := map[string]float64{}
	raw := map[string]map[string]any{}
	for _, u := range list {
		id, _ := u["id"].(string)
		if id == "" {
			continue
		}
		raw[id] = u
		c := prevUpstreamCounter{}
		if cm, ok := u["counters"].(map[string]any); ok {
			c.attempts = int64(math.Round(numAny(cm["attempts"])))
			c.errors = int64(math.Round(numAny(cm["errors"])))
			c.tokens = int64(math.Round(numAny(cm["tokens"])))
		}
		counters[id] = c
		if sc, ok := u["score"]; ok && sc != nil {
			if f, ok2 := sc.(float64); ok2 {
				scores[id] = f
			}
		}
	}
	_ = raw
	return counters, scores, nil
}

func (r *ReportRecorder) baseline() {
	if r.g == nil {
		return
	}
	var ov map[string]any
	var counters stats.CountersSnapshot
	var rlSnap map[string]any
	if r.g.Stats != nil {
		counters = r.g.Stats.CountersSnapshot()
	}
	if r.g.RateLimiter != nil {
		rlSnap = r.g.RateLimiter.Snapshot(time.Now().UnixMilli())
	}
	ov = r.g.buildSnapshot()
	up, _, _ := snapshotUpstreamCounters(ov)
	r.mu.Lock()
	r.prevCounters = counters
	r.prevCountersSet = true
	r.prevRL = parsePrevRateLimit(rlSnap)
	r.prevRLSet = true
	r.prevUpstreams = up
	r.mu.Unlock()
}

func parsePrevRateLimit(snap map[string]any) prevRateLimitState {
	out := prevRateLimitState{scopes: emptyRateScopes()}
	if snap == nil {
		return out
	}
	out.enabled = boolAny(snap["enabled"])
	out.activeRequests = int64(math.Round(numAny(snap["activeRequests"])))
	out.activeKeys = int64(math.Round(numAny(snap["activeKeys"])))
	out.windowRequests = int64(math.Round(numAny(snap["windowRequests"])))
	out.windowTokens = int64(math.Round(numAny(snap["windowTokens"])))
	if tm, ok := snap["totals"].(map[string]any); ok {
		out.rejected = int64(math.Round(numAny(tm["rejected"])))
		switch sm := tm["rejectedByScope"].(type) {
		case map[string]int64:
			for k, v := range sm {
				out.scopes[k] = v
			}
		case map[string]any:
			for k, v := range sm {
				out.scopes[k] = int64(math.Round(numAny(v)))
			}
		}
	}
	return out
}

func deltaI(cur, prev int64) int64 {
	d := cur - prev
	if d > 0 {
		return d
	}
	return 0
}

func (r *ReportRecorder) Start() {
	if r == nil || r.g == nil {
		return
	}
	r.mu.Lock()
	if r.started || r.closed {
		r.mu.Unlock()
		return
	}
	if err := r.initPathsLocked(); err != nil {
		r.mu.Unlock()
		r.logf("warn", fmt.Sprintf("[报表] 记录器启动失败：%v", err))
		return
	}
	r.loadLocked()
	r.started = true
	r.lastSampleAt = time.Now().UnixMilli()
	stopCh := make(chan struct{})
	r.timerStop = stopCh
	resumed := r.activeID != ""
	resumedName := ""
	if idx := r.activeIndexLocked(); idx >= 0 {
		resumedName = r.sessions[idx].Name
	}
	count := len(r.activeSamples)
	r.mu.Unlock()

	r.baseline()

	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				r.tick()
			}
		}
	}()
	if resumed {
		r.logf("info", fmt.Sprintf("[报表] 已恢复未结束的高峰记录「%s」（已记录 %d 个采样点）", resumedName, count))
	}
}

func (r *ReportRecorder) Stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if !r.started && r.activeID == "" {
		r.closed = true
		r.mu.Unlock()
		return
	}
	r.closed = true
	if r.timerStop != nil {
		close(r.timerStop)
		r.timerStop = nil
	}
	if idx := r.activeIndexLocked(); idx >= 0 {
		r.sessions[idx].SampleCount = int64(len(r.activeSamples))
	}
	if r.currentBucket != nil && r.currentBucket.Samples > 0 {
		r.history = append(r.history, *r.currentBucket)
		r.currentBucket = nil
		r.historyDirty = true
	}
	r.pruneHistoryLocked(time.Now().UnixMilli())
	r.saveHistoryLocked()
	r.saveIndexLocked()
	r.mu.Unlock()
}

func (r *ReportRecorder) Configure(cfg *config.Config) {
	if r == nil || cfg == nil {
		return
	}
	now := time.Now().UnixMilli()
	r.mu.Lock()
	if r.started {
		r.cfg = cfg.Report
		r.pruneHistoryLocked(now)
		r.mu.Unlock()
		if !cfg.Report.Enabled {
			_, _ = r.stopActiveInternal("disabled", false, now)
		}
		r.mu.Lock()
		if r.started {
			r.saveIndexLocked()
		}
		r.mu.Unlock()
		return
	}
	r.cfg = cfg.Report
	r.mu.Unlock()
}

func defaultSessionName(now int64) string {
	t := time.UnixMilli(now)
	return fmt.Sprintf("高峰记录 %02d-%02d %02d:%02d", int(t.Month()), t.Day(), t.Hour(), t.Minute())
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func (r *ReportRecorder) publicMetaLocked(m SessionMeta, now int64) map[string]any {
	end := now
	if m.EndAt != nil {
		end = *m.EndAt
	}
	live := m.ID == r.activeID && r.activeID != ""
	sampleCount := m.SampleCount
	if live {
		sampleCount = int64(len(r.activeSamples))
	}
	var endOut any
	if m.EndAt != nil {
		endOut = *m.EndAt
	}
	elapsed := end - m.StartAt
	if elapsed < 0 {
		elapsed = 0
	}
	return map[string]any{
		"id": m.ID, "name": m.Name, "note": m.Note, "status": m.Status,
		"startAt": m.StartAt, "endAt": endOut, "createdAt": m.CreatedAt,
		"auto": m.Auto, "autoStopAt": m.AutoStopAt, "trigger": m.Trigger,
		"stoppedReason": m.StoppedReason, "elapsedMs": elapsed,
		"sampleCount": sampleCount, "live": live,
	}
}

func (r *ReportRecorder) StartSession(name, note string, durationMin float64, auto bool, trigger, autoKey string, autoStopAt, now int64) (map[string]any, *ReportError) {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	r.mu.Lock()
	r.refreshSharedLocked()
	cfg := r.cfg
	if !cfg.Enabled {
		r.mu.Unlock()
		return nil, &ReportError{Status: 400, Code: "report_disabled", Message: "报表记录功能已在配置中关闭（report.enabled=false）"}
	}
	if r.activeID != "" {
		an := ""
		if idx := r.activeIndexLocked(); idx >= 0 {
			an = r.sessions[idx].Name
		}
		r.mu.Unlock()
		return nil, &ReportError{Status: 409, Code: "recording_active", Message: fmt.Sprintf("已有正在进行的记录「%s」，请先停止当前记录", an)}
	}
	maxHours := cfg.MaxSessionHours
	if math.IsNaN(maxHours) || maxHours < 1 {
		maxHours = 12
	}
	maxMs := int64(maxHours * 3600000)
	stopAt := now + maxMs
	if !auto && durationMin > 0 && !math.IsNaN(durationMin) {
		d := now + int64(math.Round(durationMin*60000))
		if d < stopAt {
			stopAt = d
		}
	}
	if auto && autoStopAt > 0 && autoStopAt < stopAt {
		stopAt = autoStopAt
	}
	cleanName := strings.TrimSpace(name)
	if len([]rune(cleanName)) > 80 {
		cleanName = string([]rune(cleanName)[:80])
	}
	if cleanName == "" {
		cleanName = defaultSessionName(now)
	}
	cleanNote := strings.TrimSpace(note)
	if len([]rune(cleanNote)) > 300 {
		cleanNote = string([]rune(cleanNote)[:300])
	}
	meta := SessionMeta{
		ID:   fmt.Sprintf("rec-%s-%s", strconv.FormatInt(now, 36), randomHex(3)),
		Name: cleanName, Note: cleanNote, Status: "recording", StartAt: now, CreatedAt: now,
		Auto: auto, AutoStopAt: stopAt, Trigger: trigger, AutoKey: autoKey,
	}
	if meta.Trigger == "" {
		meta.Trigger = "manual"
	}
	if r.dir == "" {
		if err := r.initPathsLocked(); err != nil {
			r.mu.Unlock()
			return nil, &ReportError{Status: 500, Code: "io_error", Message: "创建记录失败：" + err.Error()}
		}
	}
	if err := os.WriteFile(r.sessionPath(meta.ID), nil, 0o600); err != nil {
		r.mu.Unlock()
		return nil, &ReportError{Status: 500, Code: "io_error", Message: "创建记录失败：" + err.Error()}
	}
	r.sessions = append(r.sessions, meta)
	r.activeID = meta.ID
	r.activeSamples = []Point{}
	pub := r.publicMetaLocked(meta, now)
	r.saveIndexLocked()
	r.mu.Unlock()
	minutes := float64(stopAt-now) / 60000
	dur := fmt.Sprintf("%.0f 秒", math.Round(float64(stopAt-now)/1000))
	if minutes >= 1 {
		dur = fmt.Sprintf("%.0f 分钟", math.Round(minutes))
	}
	prefix := "开始记录"
	if auto {
		prefix = "自动开始记录"
	}
	level := "admin"
	if auto {
		level = "info"
	}
	trig := ""
	if auto && trigger != "" {
		trig = "（" + trigger + "）"
	}
	r.logf(level, fmt.Sprintf("[报表] %s「%s」%s，最长记录 %s", prefix, cleanName, trig, dur))
	return pub, nil
}

func (r *ReportRecorder) pruneSessionsLocked() {
	maxSessions := r.cfg.MaxSessions
	if math.IsNaN(maxSessions) || maxSessions < 5 {
		maxSessions = 20
	}
	activeID := r.activeID
	active := []SessionMeta{}
	rest := []SessionMeta{}
	for _, m := range r.sessions {
		if m.ID == activeID {
			active = append(active, m)
		} else {
			rest = append(rest, m)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return rest[i].StartAt > rest[j].StartAt })
	keepN := int(maxSessions) - len(active)
	if keepN < 0 {
		keepN = 0
	}
	if keepN > len(rest) {
		keepN = len(rest)
	}
	for _, m := range rest[keepN:] {
		_ = os.Remove(r.sessionPath(m.ID))
		r.sharedDel("session:" + m.ID)
	}
	r.sessions = append(active, rest[:keepN]...)
}

func (r *ReportRecorder) stopActiveLocked(reason string, now int64, names map[string]string) (map[string]any, *Report) {
	r.refreshSharedLocked()
	idx := r.activeIndexLocked()
	if idx < 0 {
		return nil, nil
	}
	meta := r.sessions[idx]
	if r.dist != nil && r.dist.Redis() != nil && len(r.activeSamples) > 0 {
		var sb strings.Builder
		for i := range r.activeSamples {
			if b, err := json.Marshal(r.activeSamples[i]); err == nil {
				sb.Write(b)
				sb.WriteByte('\n')
			}
		}
		r.sharedPut("session:"+meta.ID, []byte(sb.String()))
	}
	meta.EndAt = &now
	meta.Status = "completed"
	meta.StoppedReason = reason
	meta.SampleCount = int64(len(r.activeSamples))
	r.sessions[idx] = meta
	repMeta := ReportMetaInput{
		ID: meta.ID, Name: meta.Name, Note: meta.Note, Source: "recording", Status: "completed",
		Auto: meta.Auto, Trigger: meta.Trigger, StoppedReason: reason, StartAt: meta.StartAt, EndAt: now,
	}
	rep := buildReport(repMeta, r.activeSamples, names, now)
	if reason == "manual" && meta.Auto && meta.AutoKey != "" {
		r.dismissedAuto[meta.AutoKey] = true
	}
	pub := r.publicMetaLocked(meta, now)
	samples := len(r.activeSamples)
	r.activeID = ""
	r.activeSamples = []Point{}
	r.pruneSessionsLocked()
	r.saveIndexLocked()
	reasonText := "手动停止"
	switch reason {
	case "disabled":
		reasonText = "记录功能关闭"
	case "auto-window":
		reasonText = "高峰时段结束"
	case "max-duration":
		reasonText = "达到最长记录时长"
	default:
		if reason != "manual" {
			reasonText = reason
		}
	}
	level := "info"
	if reason == "manual" {
		level = "admin"
	}
	r.logf(level, fmt.Sprintf("[报表] 停止记录「%s」（%s），共 %d 个采样点、%d 秒", meta.Name, reasonText, samples, (now-meta.StartAt)/1000))
	return pub, &rep
}

func (r *ReportRecorder) stopActiveInternal(reason string, sample bool, now int64) (map[string]any, *Report) {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	r.mu.Lock()
	if r.activeID == "" {
		r.mu.Unlock()
		return nil, nil
	}
	needSample := sample && r.lastSampleAt > 0 && now-r.lastSampleAt >= 300
	r.mu.Unlock()
	if needSample {
		r.sample(now, true)
	}
	names := r.upstreamNames()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopActiveLocked(reason, now, names)
}

// StopActive 手动停止当前记录并生成报告。
func (r *ReportRecorder) StopActive(now int64) (map[string]any, *Report, *ReportError) {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	r.mu.Lock()
	hasActive := r.activeID != ""
	r.mu.Unlock()
	if !hasActive {
		return nil, nil, &ReportError{Status: 409, Code: "not_recording", Message: "当前没有正在进行的记录"}
	}
	meta, rep := r.stopActiveInternal("manual", true, now)
	return meta, rep, nil
}

func (r *ReportRecorder) listSessionsLocked(now int64) []map[string]any {
	list := append([]SessionMeta(nil), r.sessions...)
	sort.SliceStable(list, func(i, j int) bool { return list[i].StartAt > list[j].StartAt })
	out := make([]map[string]any, 0, len(list))
	for _, m := range list {
		out = append(out, r.publicMetaLocked(m, now))
	}
	return out
}

func (r *ReportRecorder) Status(now int64) map[string]any {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshSharedLocked()
	cfg := r.cfg
	win := currentPeakWindow(now, cfg.AutoPeakEnabled, cfg.AutoPeakWindows)
	var rec any
	if idx := r.activeIndexLocked(); idx >= 0 {
		rec = r.publicMetaLocked(r.sessions[idx], now)
	}
	histFrom := any(nil)
	if len(r.history) > 0 {
		histFrom = r.history[0].T
	} else if r.currentBucket != nil {
		histFrom = r.currentBucket.T
	}
	bucketCount := len(r.history)
	if r.currentBucket != nil && r.currentBucket.Samples > 0 {
		bucketCount++
	}
	var autoActive any
	if win != nil {
		autoActive = map[string]any{"window": win.Window, "key": win.Key, "startAt": win.StartAt, "endAt": win.EndAt}
	}
	hours := cfg.HistoryHours
	if math.IsNaN(hours) {
		hours = 24
	}
	interval := cfg.SampleIntervalMs
	if math.IsNaN(interval) {
		interval = 5000
	}
	maxSessions := cfg.MaxSessions
	if math.IsNaN(maxSessions) {
		maxSessions = 20
	}
	maxHours := cfg.MaxSessionHours
	if math.IsNaN(maxHours) {
		maxHours = 12
	}
	return map[string]any{
		"ok": true, "recording": rec, "sessions": r.listSessionsLocked(now),
		"history": map[string]any{
			"enabled": cfg.Enabled, "hours": hours, "bucketSec": HistoryBucketMs / 1000,
			"from": histFrom, "to": now, "bucketCount": bucketCount,
		},
		"config": map[string]any{
			"enabled": cfg.Enabled, "sampleIntervalMs": interval, "historyHours": hours,
			"maxSessions": maxSessions, "maxSessionHours": maxHours,
			"autoPeakEnabled": cfg.AutoPeakEnabled, "autoPeakWindows": append([]string{}, cfg.AutoPeakWindows...),
		},
		"autoPeak": map[string]any{
			"enabled": cfg.AutoPeakEnabled, "windows": append([]string{}, cfg.AutoPeakWindows...), "active": autoActive,
		},
		"serverNow": now,
	}
}

func (r *ReportRecorder) StatusBrief(now int64) map[string]any {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshSharedLocked()
	cfg := r.cfg
	var active any
	if idx := r.activeIndexLocked(); idx >= 0 {
		m := r.sessions[idx]
		active = map[string]any{
			"id": m.ID, "name": m.Name, "startAt": m.StartAt, "auto": m.Auto,
			"elapsedMs": maxInt64v(0, now-m.StartAt), "sampleCount": len(r.activeSamples),
		}
	}
	hours := cfg.HistoryHours
	if math.IsNaN(hours) {
		hours = 24
	}
	return map[string]any{
		"enabled": cfg.Enabled, "recording": r.activeID != "", "active": active,
		"sessions": len(r.sessions), "historyHours": hours,
	}
}

func maxInt64v(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (r *ReportRecorder) sampleErrorThrottled(msg string) {
	now := time.Now().UnixMilli()
	if now-r.lastAppendErrAt > 60000 {
		r.lastAppendErrAt = now
		r.logf("warn", "[报表] "+msg)
	}
}

func (r *ReportRecorder) sample(now int64, force bool) *Point {
	if r == nil || r.g == nil {
		return nil
	}
	ov := r.g.buildSnapshot()
	var counters stats.CountersSnapshot
	if r.g.Stats != nil {
		counters = r.g.Stats.CountersSnapshot()
	}
	var rlSnap map[string]any
	if r.g.RateLimiter != nil {
		rlSnap = r.g.RateLimiter.Snapshot(now)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	intervalMs := r.cfg.SampleIntervalMs
	if math.IsNaN(intervalMs) || intervalMs < 1000 {
		intervalMs = 5000
	}
	dtMs := int64(intervalMs)
	if r.lastSampleAt > 0 {
		dtMs = now - r.lastSampleAt
		if dtMs < 0 {
			dtMs = 0
		}
	}
	if force && dtMs < 50 {
		return nil
	}
	if dtMs < 1 {
		dtMs = 1
	}
	point := emptyPoint(now)
	point.T = now
	point.DtMs = dtMs
	point.Samples = 1

	var totals stats.Summary
	if t, ok := ov["totals"].(stats.Summary); ok {
		totals = t
	}
	point.Active = float64(totals.ActiveRequests)
	point.ActiveMax = totals.ActiveRequests
	point.ActiveStreams = float64(totals.ActiveStreams)
	point.ActiveStreamsMax = totals.ActiveStreams
	point.ActiveTokens = float64(totals.ActiveTokens)
	point.ActiveTokensMax = totals.ActiveTokens

	curT := counters.Totals
	var prevT stats.CountersTotals
	if r.prevCountersSet {
		prevT = r.prevCounters.Totals
	}
	point.Completed = deltaI(curT.Completed, prevT.Completed)
	point.Success = deltaI(curT.Success, prevT.Success)
	point.Errors = deltaI(curT.Errors, prevT.Errors)
	point.ClientErrors = deltaI(curT.ClientErrors, prevT.ClientErrors)
	point.ClientAborts = deltaI(curT.ClientAborts, prevT.ClientAborts)
	point.Retries = deltaI(curT.Retries, prevT.Retries)
	point.TokensIn = deltaI(curT.TokensIn, prevT.TokensIn)
	point.TokensOut = deltaI(curT.TokensOut, prevT.TokensOut)
	point.TtftCount = deltaI(curT.TtftCount, prevT.TtftCount)
	if curT.TtftSum > prevT.TtftSum {
		point.TtftSum = curT.TtftSum - prevT.TtftSum
	}
	for i := 0; i < ttftHistLen(); i++ {
		var c, p int64
		if i < len(curT.TtftHist) {
			c = curT.TtftHist[i]
		}
		if i < len(prevT.TtftHist) {
			p = prevT.TtftHist[i]
		}
		point.TtftHist[i] = deltaI(c, p)
	}
	for code, v := range curT.StatusCodes {
		var pv int64
		if prevT.StatusCodes != nil {
			pv = prevT.StatusCodes[code]
		}
		if d := deltaI(v, pv); d > 0 {
			point.StatusCodes[strconv.Itoa(code)] = d
		}
	}

	// 模型维度：计数取累计差值，activeMax 取当前快照
	liveModelActive := map[string]int64{}
	if list, ok := ov["models"].([]map[string]any); ok {
		for _, m := range list {
			name, _ := m["name"].(string)
			if name != "" {
				liveModelActive[name] = int64(math.Round(numAny(m["activeRequests"])))
			}
		}
	}
	modelNames := map[string]bool{}
	for name := range counters.Models {
		modelNames[name] = true
	}
	if r.prevCountersSet {
		for name := range r.prevCounters.Models {
			modelNames[name] = true
		}
	}
	for name := range liveModelActive {
		modelNames[name] = true
	}
	for name := range modelNames {
		c := counters.Models[name]
		var p stats.ModelCounters
		if r.prevCountersSet {
			p = r.prevCounters.Models[name]
		}
		entry := PointModel{
			Completed: deltaI(c.Completed, p.Completed), Success: deltaI(c.Success, p.Success),
			Errors: deltaI(c.Errors, p.Errors), ClientErrors: deltaI(c.ClientErrors, p.ClientErrors),
			ClientAborts: deltaI(c.ClientAborts, p.ClientAborts),
			TokensIn:     deltaI(c.TokensIn, p.TokensIn), TokensOut: deltaI(c.TokensOut, p.TokensOut),
			TtftCount: deltaI(c.TtftCount, p.TtftCount), ActiveMax: liveModelActive[name],
		}
		if c.TtftSum > p.TtftSum {
			entry.TtftSum = c.TtftSum - p.TtftSum
		}
		if entry.Completed != 0 || entry.Success != 0 || entry.Errors != 0 || entry.ClientErrors != 0 ||
			entry.ClientAborts != 0 || entry.TokensIn != 0 || entry.TokensOut != 0 || entry.TtftCount != 0 || entry.ActiveMax != 0 {
			point.Models[name] = entry
		}
	}

	// 限流维度
	if rlSnap != nil {
		curRL := parsePrevRateLimit(rlSnap)
		var prevRL prevRateLimitState
		if r.prevRLSet {
			prevRL = r.prevRL
		}
		point.RateLimited = deltaI(curRL.rejected, prevRL.rejected)
		for _, scope := range rateRejectScopes {
			point.RateLimitedScopes[scope] = deltaI(curRL.scopes[scope], prevRL.scopes[scope])
		}
		if curRL.enabled {
			point.RateLimitActive = float64(curRL.activeRequests)
			point.RateLimitActiveKeys = curRL.activeKeys
			point.RateLimitWindowRequests = float64(curRL.windowRequests)
			point.RateLimitWindowTokens = float64(curRL.windowTokens)
		}
		r.prevRL = curRL
		r.prevRLSet = true
	}

	// 上游实例维度
	curUp, scores, _ := snapshotUpstreamCounters(ov)
	if list, ok := ov["upstreams"].([]map[string]any); ok {
		for _, u := range list {
			id, _ := u["id"].(string)
			if id == "" {
				continue
			}
			c := curUp[id]
			p := r.prevUpstreams[id]
			score := 0.0
			scoreSamples := int64(0)
			if sc, ok2 := scores[id]; ok2 {
				score = sc
				scoreSamples = 1
			}
			pool, _ := u["pool"].(map[string]any)
			poolEnabled := pool != nil && boolAny(pool["enabled"])
			queueMax := int64(0)
			poolLimit := int64(0)
			if poolEnabled {
				queueMax = int64(math.Round(numAny(pool["queued"])))
				lim := int64(math.Round(numAny(pool["limit"])))
				if lim > 0 {
					poolLimit = lim
				}
			}
			over := int64(0)
			if boolAny(u["overloaded"]) {
				over = 1
			}
			cool := int64(0)
			if boolAny(u["cooling"]) {
				cool = 1
			}
			point.Upstreams[id] = PointUpstream{
				Attempts: deltaI(c.attempts, p.attempts), Tokens: deltaI(c.tokens, p.tokens),
				Errors:            deltaI(c.errors, p.errors),
				ActiveMax:         int64(math.Round(numAny(u["inflightRequests"]))),
				InflightTokensMax: int64(math.Round(numAny(u["inflightTokens"]))),
				ScoreSum:          score, ScoreSamples: scoreSamples,
				OverloadedSamples: over, CoolingSamples: cool, Samples: 1,
				PoolQueuedMax: queueMax, PoolLimitMin: poolLimit,
			}
		}
	}
	r.prevUpstreams = curUp

	if h, ok := ov["health"].(map[string]any); ok {
		point.Resources = PointResources{
			RssMbMax: numAny(h["rssMb"]), HeapUsedMbMax: numAny(h["heapUsedMb"]),
			EventLoopLagMsMax: numAny(h["eventLoopLagMs"]),
		}
	}

	r.prevCounters = counters
	r.prevCountersSet = true
	r.lastSampleAt = now

	if idx := r.activeIndexLocked(); idx >= 0 {
		r.activeSamples = append(r.activeSamples, point)
		r.sessions[idx].SampleCount = int64(len(r.activeSamples))
		id := r.sessions[idx].ID
		line, err := json.Marshal(point)
		if err == nil {
			f, ferr := os.OpenFile(r.sessionPath(id), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if ferr == nil {
				_, werr := f.Write(append(line, '\n'))
				cerr := f.Close()
				if werr != nil || cerr != nil {
					r.sampleErrorThrottled("写入记录文件失败")
				}
			} else {
				r.sampleErrorThrottled("打开记录文件失败：" + ferr.Error())
			}
		}
	}
	minuteStart := (now / HistoryBucketMs) * HistoryBucketMs
	if r.currentBucket != nil && r.currentBucket.T != minuteStart {
		r.finalizeBucketLocked()
	}
	if r.currentBucket == nil {
		b := emptyPoint(minuteStart)
		r.currentBucket = &b
	}
	mergePointInto(r.currentBucket, &point)
	r.historyDirty = true
	return &point
}

func (r *ReportRecorder) finalizeBucketLocked() {
	if r.currentBucket == nil {
		return
	}
	if r.currentBucket.Samples > 0 {
		r.history = append(r.history, *r.currentBucket)
		r.historyDirty = true
	}
	r.currentBucket = nil
}

func (r *ReportRecorder) tick() {
	if r == nil || r.g == nil {
		return
	}
	r.mu.Lock()
	if r.closed || r.tickBusy || !r.started {
		r.mu.Unlock()
		return
	}
	r.tickBusy = true
	cfg := r.cfg
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.tickBusy = false
		r.mu.Unlock()
	}()
	now := time.Now().UnixMilli()
	if !cfg.Enabled {
		if r.activeIDExists() {
			_, _ = r.stopActiveInternal("disabled", false, now)
		}
		return
	}
	win := currentPeakWindow(now, cfg.AutoPeakEnabled, cfg.AutoPeakWindows)
	if win == nil {
		r.mu.Lock()
		if len(r.dismissedAuto) > 0 {
			r.dismissedAuto = map[string]bool{}
		}
		r.mu.Unlock()
	} else {
		r.mu.Lock()
		noActive := r.activeID == ""
		dismissed := r.dismissedAuto[win.Key]
		r.mu.Unlock()
		if noActive && !dismissed {
			_, _ = r.StartSession("", "", 0, true, "auto-peak:"+win.Window, win.Key, win.EndAt, now)
		}
	}
	// 自动停止判断
	r.mu.Lock()
	var stopReason string
	stopAt := int64(0)
	if idx := r.activeIndexLocked(); idx >= 0 {
		m := r.sessions[idx]
		stopAt = m.AutoStopAt
		if stopAt == 0 {
			maxH := cfg.MaxSessionHours
			if math.IsNaN(maxH) || maxH < 1 {
				maxH = 12
			}
			stopAt = m.StartAt + int64(maxH*3600000)
		}
		if now >= stopAt {
			if m.Auto && m.AutoStopAt > 0 && m.AutoStopAt <= now {
				stopReason = "auto-window"
			} else {
				stopReason = "max-duration"
			}
		}
	}
	lastSample := r.lastSampleAt
	interval := int64(cfg.SampleIntervalMs)
	if math.IsNaN(cfg.SampleIntervalMs) || interval < 1000 {
		interval = 5000
	}
	r.mu.Unlock()
	if stopReason != "" {
		_, _ = r.stopActiveInternal(stopReason, true, now)
		return
	}
	if now-lastSample >= interval {
		r.sample(now, false)
	}
	r.mu.Lock()
	minuteStart := (now / HistoryBucketMs) * HistoryBucketMs
	if r.currentBucket != nil && r.currentBucket.T != minuteStart {
		r.finalizeBucketLocked()
		r.pruneHistoryLocked(now)
		r.saveHistoryLocked()
	} else if r.historyDirty && now-r.lastHistorySaveAt >= 60000 {
		r.pruneHistoryLocked(now)
		r.saveHistoryLocked()
	}
	r.mu.Unlock()
}

func (r *ReportRecorder) activeIDExists() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activeID != ""
}

func (r *ReportRecorder) historyPointsLocked() []Point {
	out := append([]Point(nil), r.history...)
	remote := r.historyRemotePointsLocked()
	if len(remote) > 0 {
		merged := map[int64]*Point{}
		add := func(p Point) {
			if cp, ok := merged[p.T]; ok {
				mergePointInto(cp, &p)
				return
			}
			cp := p
			merged[p.T] = &cp
		}
		for _, p := range out {
			add(p)
		}
		for _, p := range remote {
			add(p)
		}
		out = out[:0]
		for _, p := range merged {
			out = append(out, *p)
		}
	}
	if r.currentBucket != nil && r.currentBucket.Samples > 0 {
		b := *r.currentBucket
		// 深拷贝 map 字段，避免随后被采样修改
		raw, _ := json.Marshal(b)
		var cp Point
		if json.Unmarshal(raw, &cp) == nil {
			normalizePointMaps(&cp)
			out = append(out, cp)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

func (r *ReportRecorder) HistoryReport(from, to int64, name, note string, now int64) (map[string]any, *Report, *ReportError) {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	if to <= from {
		return nil, nil, &ReportError{Status: 400, Code: "invalid_range", Message: "时间范围无效：from 必须小于 to（Unix 毫秒时间戳）"}
	}
	names := r.upstreamNames()
	r.mu.Lock()
	all := r.historyPointsLocked()
	points := make([]Point, 0)
	for _, p := range all {
		if p.Samples > 0 && p.T < to && p.T+HistoryBucketMs > from {
			points = append(points, p)
		}
	}
	r.mu.Unlock()
	if len(points) == 0 {
		return nil, nil, &ReportError{Status: 400, Code: "no_history_data", Message: "所选时段没有历史采样数据（可能超出历史保留时长，或网关刚启动）"}
	}
	cleanName := strings.TrimSpace(name)
	if len([]rune(cleanName)) > 80 {
		cleanName = string([]rune(cleanName)[:80])
	}
	if cleanName == "" {
		cleanName = "历史区间运行报告"
	}
	cleanNote := strings.TrimSpace(note)
	if len([]rune(cleanNote)) > 300 {
		cleanNote = string([]rune(cleanNote)[:300])
	}
	meta := map[string]any{
		"id": fmt.Sprintf("hist-%s", strconv.FormatInt(now, 36)), "name": cleanName, "note": cleanNote,
		"source": "history", "status": "completed", "startAt": from, "endAt": to,
		"generatedAt": now, "trigger": "history",
	}
	rep := buildReport(ReportMetaInput{
		ID: meta["id"].(string), Name: cleanName, Note: cleanNote, Source: "history", Status: "completed",
		Trigger: "history", StartAt: from, EndAt: to,
	}, points, names, now)
	return meta, &rep, nil
}

func (r *ReportRecorder) GetSessionReport(id string, now int64) (map[string]any, *Report, *ReportError) {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	if !sessionIDPattern.MatchString(id) {
		return nil, nil, &ReportError{Status: 404, Code: "not_found", Message: "记录不存在"}
	}
	names := r.upstreamNames()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshSharedLocked()
	idx := -1
	for i := range r.sessions {
		if r.sessions[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, nil, &ReportError{Status: 404, Code: "not_found", Message: "记录不存在"}
	}
	meta := r.sessions[idx]
	pub := r.publicMetaLocked(meta, now)
	if r.activeID == id {
		rep := buildReport(ReportMetaInput{
			ID: meta.ID, Name: meta.Name, Note: meta.Note, Source: "recording", Status: "recording", Live: true,
			Auto: meta.Auto, Trigger: meta.Trigger, StartAt: meta.StartAt, EndAt: now,
		}, r.activeSamples, names, now)
		return pub, &rep, nil
	}
	samples := []Point{}
	if f, err := os.Open(r.sessionPath(id)); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var pt Point
			if json.Unmarshal([]byte(line), &pt) == nil {
				normalizePointMaps(&pt)
				samples = append(samples, pt)
			}
		}
		_ = f.Close()
	} else if raw, ok := r.sharedGet("session:" + id); ok {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var pt Point
			if json.Unmarshal([]byte(line), &pt) == nil {
				normalizePointMaps(&pt)
				samples = append(samples, pt)
			}
		}
	}
	rep := buildReport(ReportMetaInput{
		ID: meta.ID, Name: meta.Name, Note: meta.Note, Source: "recording", Status: meta.Status,
		Auto: meta.Auto, Trigger: meta.Trigger, StoppedReason: meta.StoppedReason, StartAt: meta.StartAt, EndAt: *meta.EndAt,
	}, samples, names, now)
	return pub, &rep, nil
}

func (r *ReportRecorder) DeleteSession(id string) *ReportError {
	if !sessionIDPattern.MatchString(id) {
		return &ReportError{Status: 404, Code: "not_found", Message: "记录不存在"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshSharedLocked()
	idx := -1
	for i := range r.sessions {
		if r.sessions[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return &ReportError{Status: 404, Code: "not_found", Message: "记录不存在"}
	}
	if r.activeID == id {
		return &ReportError{Status: 409, Code: "recording_active", Message: "正在记录中的会话不能删除，请先停止记录"}
	}
	r.sessions = append(r.sessions[:idx], r.sessions[idx+1:]...)
	_ = os.Remove(r.sessionPath(id))
	r.sharedDel("session:" + id)
	r.saveIndexLocked()
	return nil
}

// 保证 util 包在仅用 Round 的版本中不被误判未使用（util 已用于 ReportModel；此处保留编译期引用）
var _ = util.FormatLocalTime
