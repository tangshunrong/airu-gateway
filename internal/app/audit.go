package app

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

const auditFileName = "audit.jsonl"

// AuditEntry records an administrative or security-relevant action.
type AuditEntry struct {
	ID       int64  `json:"id"`
	Time     int64  `json:"time"`
	Actor    string `json:"actor"`
	Role     string `json:"role"`
	Org      string `json:"org,omitempty"`
	IP       string `json:"ip"`
	Action   string `json:"action"`
	Target   string `json:"target,omitempty"`
	Detail   string `json:"detail,omitempty"`
	OK       bool   `json:"ok"`
	PrevHash string `json:"prevHash,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

// AuditLogger keeps a bounded in-memory ring and appends JSON lines to <dataDir>/audit.jsonl.
type AuditLogger struct {
	mu         sync.Mutex
	path       string
	maxEntries int
	maxFileMb  int64
	entries    []AuditEntry
	nextID     int64
	lastHash   string
	now        func() time.Time
	shipCfg    config.AuditShipConfig
	shipCh     chan []byte
	shipStop   chan struct{}
	shipDone   chan struct{}
	metrics    *AppMetrics
	dist       *DistributedStore
}

// SetDistributed enables Redis-backed shared audit log storage across replicas.
func (a *AuditLogger) SetDistributed(ds *DistributedStore) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.dist = ds
	a.mu.Unlock()
}

func NewAuditLogger(dataDir string, maxEntries int, maxFileMb int64) *AuditLogger {
	if maxEntries < 100 {
		maxEntries = 5000
	}
	if maxFileMb < 1 {
		maxFileMb = 20
	}
	a := &AuditLogger{maxEntries: maxEntries, maxFileMb: maxFileMb, now: time.Now}
	if strings.TrimSpace(dataDir) != "" {
		a.path = filepath.Join(dataDir, auditFileName)
	}
	a.load()
	return a
}

func auditHash(prev string, e AuditEntry) string {
	msg := prev + "|" + fmt.Sprintf("%d|%d|%s|%s|%s|%s|%s|%s|%t", e.ID, e.Time, e.Actor, e.Role, e.IP, e.Action, e.Target, e.Detail, e.OK)
	if e.Org != "" {
		msg += "|org=" + e.Org
	}
	sum := sha256.Sum256([]byte(msg))
	return hex.EncodeToString(sum[:])
}

func readAuditFile(path string, fn func(AuditEntry) bool) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if !fn(e) {
			return
		}
	}
}

func (a *AuditLogger) load() {
	if a.path == "" {
		return
	}
	// Recover the tail hash across the rotated file so new entries continue the chain.
	lastHash := ""
	readAuditFile(a.path+".1", func(e AuditEntry) bool {
		if e.Hash != "" {
			lastHash = e.Hash
		}
		return true
	})
	tail := make([]AuditEntry, 0)
	readAuditFile(a.path, func(e AuditEntry) bool {
		tail = append(tail, e)
		if e.ID > a.nextID {
			a.nextID = e.ID
		}
		if e.Hash != "" {
			lastHash = e.Hash
		}
		return true
	})
	a.lastHash = lastHash
	if len(tail) > a.maxEntries {
		tail = tail[len(tail)-a.maxEntries:]
	}
	a.entries = tail
}

func (a *AuditLogger) rotateIfNeededLocked() {
	if a.path == "" || a.maxFileMb <= 0 {
		return
	}
	st, err := os.Stat(a.path)
	if err != nil || st.Size() < a.maxFileMb*1024*1024 {
		return
	}
	backup := a.path + ".1"
	_ = os.Remove(backup)
	_ = os.Rename(a.path, backup)
}

// Add appends an audit entry and returns it (org empty for backward compatibility).
func (a *AuditLogger) Add(actor, role, ip, action, target, detail string, ok bool) AuditEntry {
	return a.AddOrg(actor, role, "", ip, action, target, detail, ok)
}

// AddOrg appends an audit entry scoped to an organization (empty org = global).
func (a *AuditLogger) AddOrg(actor, role, org, ip, action, target, detail string, ok bool) AuditEntry {
	if a == nil {
		return AuditEntry{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	nowMs := a.now().UnixMilli()
	if a.nextID == 0 {
		a.nextID = nowMs
	}
	e := AuditEntry{
		Time: nowMs, Actor: strings.TrimSpace(actor), Role: role, Org: strings.TrimSpace(org), IP: ip,
		Action: action, Target: target, Detail: detail, OK: ok,
	}
	sharedOK := false
	if a.dist != nil && a.dist.Redis() != nil {
		if se, ok := a.appendSharedLocked(e, nowMs); ok {
			e = se
			sharedOK = true
		}
	}
	if !sharedOK {
		a.nextID++
		e.ID = a.nextID
		e.PrevHash = a.lastHash
		e.Hash = auditHash(e.PrevHash, e)
	}
	a.lastHash = e.Hash
	if e.ID > a.nextID {
		a.nextID = e.ID
	}
	a.entries = append(a.entries, e)
	if len(a.entries) > a.maxEntries {
		a.entries = a.entries[len(a.entries)-a.maxEntries:]
	}
	var lineBytes []byte
	if b, err := json.Marshal(e); err == nil {
		lineBytes = b
	}
	if a.path != "" && len(lineBytes) > 0 {
		if err := os.MkdirAll(filepath.Dir(a.path), 0o750); err == nil {
			a.rotateIfNeededLocked()
			if f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.Write(append(append([]byte(nil), lineBytes...), '\n'))
				_ = f.Close()
				_ = os.Chmod(a.path, 0o600)
			}
		}
	}
	if a.shipCh != nil && len(lineBytes) > 0 {
		select {
		case a.shipCh <- lineBytes:
		default:
			if a.metrics != nil {
				a.metrics.IncAuditShip("dropped")
			}
		}
	}
	return e
}

// appendSharedLocked appends an entry to the Redis-shared audit list under a short distributed lock.
func (a *AuditLogger) appendSharedLocked(base AuditEntry, nowMs int64) (AuditEntry, bool) {
	ds := a.dist
	if ds == nil || ds.Redis() == nil {
		return AuditEntry{}, false
	}
	token := randomHexBytesLocal(10)
	locked := false
	for i := 0; i < 20; i++ {
		ok, err := ds.AcquireLock("audit", token, 3000)
		if err != nil {
			return AuditEntry{}, false
		}
		if ok {
			locked = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !locked {
		return AuditEntry{}, false
	}
	defer ds.ReleaseLock("audit", token)
	lastHash := a.lastHash
	var lastID int64
	if b, ok, err := ds.GetBytes("audit:lastHash"); err != nil {
		return AuditEntry{}, false
	} else if ok && len(b) > 0 {
		lastHash = string(b)
	}
	if b, ok, err := ds.GetBytes("audit:lastID"); err == nil && ok && len(b) > 0 {
		lastID, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	} else if err != nil {
		return AuditEntry{}, false
	}
	if a.nextID > lastID {
		lastID = a.nextID
	}
	e := base
	e.ID = lastID + 1
	e.PrevHash = lastHash
	e.Hash = auditHash(e.PrevHash, e)
	line, err := json.Marshal(e)
	if err != nil {
		return AuditEntry{}, false
	}
	rc := ds.Redis()
	if err := rc.RPush(ds.Key("audit", "entries"), string(line)); err != nil {
		return AuditEntry{}, false
	}
	keep := a.maxEntries
	if keep < 1000 {
		keep = 1000
	}
	_ = rc.LTrim(ds.Key("audit", "entries"), -int64(keep*4), -1)
	if err := ds.SetBytes("audit:lastHash", []byte(e.Hash), 0); err != nil {
		return AuditEntry{}, false
	}
	if err := ds.SetBytes("audit:lastID", []byte(strconv.FormatInt(e.ID, 10)), 0); err != nil {
		return AuditEntry{}, false
	}
	return e, true
}

func (a *AuditLogger) sharedEntriesLocked() ([]AuditEntry, bool) {
	ds := a.dist
	if ds == nil || ds.Redis() == nil {
		return nil, false
	}
	arr, err := ds.Redis().LRange(ds.Key("audit", "entries"), 0, -1)
	if err != nil {
		ds.recordError()
		return nil, false
	}
	out := make([]AuditEntry, 0, len(arr))
	for _, raw := range arr {
		if len(raw) == 0 {
			continue
		}
		var e AuditEntry
		if json.Unmarshal(raw, &e) == nil {
			out = append(out, e)
		}
	}
	return out, true
}

// Query returns newest-first entries matching filters, plus total matched count.
func (a *AuditLogger) Query(limit int, action, actor string, sinceMs, untilMs int64) ([]AuditEntry, int) {
	return a.QueryFilter(limit, action, actor, sinceMs, untilMs, "")
}

// QueryFilter is Query with an optional exact organization filter (empty = all orgs).
func (a *AuditLogger) QueryFilter(limit int, action, actor string, sinceMs, untilMs int64, org string) ([]AuditEntry, int) {
	if a == nil {
		return []AuditEntry{}, 0
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 5000 {
		limit = 5000
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entries := a.entries
	if a.dist != nil && a.dist.Redis() != nil {
		if shared, ok := a.sharedEntriesLocked(); ok {
			entries = shared
		}
	}
	out := make([]AuditEntry, 0, limit)
	total := 0
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if action != "" && !strings.EqualFold(e.Action, action) {
			continue
		}
		if actor != "" && !strings.EqualFold(e.Actor, actor) {
			continue
		}
		if org != "" && e.Org != org {
			continue
		}
		if sinceMs > 0 && e.Time < sinceMs {
			continue
		}
		if untilMs > 0 && e.Time > untilMs {
			continue
		}
		total++
		if len(out) < limit {
			out = append(out, e)
		}
	}
	return out, total
}

// Count returns number of entries in memory.
func (a *AuditLogger) Count() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.entries)
}

// ConfigureShipping enables asynchronous audit shipping to a webhook or Syslog (UDP/TCP RFC5424).
func (a *AuditLogger) ConfigureShipping(cfg config.AuditShipConfig, metrics *AppMetrics) {
	if a == nil || !cfg.Enabled || strings.TrimSpace(cfg.URL) == "" {
		return
	}
	a.mu.Lock()
	if a.shipCh != nil {
		a.mu.Unlock()
		return
	}
	a.shipCfg = cfg
	a.metrics = metrics
	a.shipCh = make(chan []byte, 1024)
	a.shipStop = make(chan struct{})
	a.shipDone = make(chan struct{})
	ch, stop, done := a.shipCh, a.shipStop, a.shipDone
	a.mu.Unlock()
	go a.shipLoop(cfg, metrics, ch, stop, done)
}

func (a *AuditLogger) shipLoop(cfg config.AuditShipConfig, metrics *AppMetrics, ch <-chan []byte, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	send := func(line []byte) {
		if err := sendAuditShipLine(cfg, line); err != nil {
			if metrics != nil {
				metrics.IncAuditShip("failure")
			}
			return
		}
		if metrics != nil {
			metrics.IncAuditShip("success")
		}
	}
	for {
		select {
		case line := <-ch:
			send(line)
		case <-stop:
			for {
				select {
				case line := <-ch:
					send(line)
				default:
					return
				}
			}
		}
	}
}

func sendAuditShipLine(cfg config.AuditShipConfig, line []byte) error {
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if cfg.Type == "syslog" {
		proto := cfg.Protocol
		addr := strings.TrimSpace(cfg.URL)
		low := strings.ToLower(addr)
		if strings.HasPrefix(low, "udp://") {
			proto, addr = "udp", addr[6:]
		} else if strings.HasPrefix(low, "tcp://") {
			proto, addr = "tcp", addr[6:]
		}
		if proto == "" {
			proto = "udp"
		}
		conn, err := net.DialTimeout(proto, addr, timeout)
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetWriteDeadline(time.Now().Add(timeout))
		host, _ := os.Hostname()
		host = strings.Map(func(r rune) rune {
			if r <= 32 || r == 127 {
				return '-'
			}
			return r
		}, host)
		if host == "" {
			host = "airu"
		}
		msg := fmt.Sprintf("<134>1 %s %s airu - AUDIT - %s", time.Now().UTC().Format(time.RFC3339), host, strings.TrimSpace(string(line)))
		if proto == "tcp" {
			msg += "\n"
		}
		_, err = io.WriteString(conn, msg)
		return err
	}
	// webhook
	req, err := http.NewRequest(http.MethodPost, cfg.URL, bytes.NewReader(line))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "airu-audit-ship/1")
	for k, v := range cfg.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("audit webhook HTTP %d", resp.StatusCode)
	}
	return nil
}

// Close flushes and stops the audit shipping worker (idempotent).
func (a *AuditLogger) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	stop := a.shipStop
	done := a.shipDone
	a.shipStop = nil
	a.shipCh = nil
	a.mu.Unlock()
	if stop != nil {
		close(stop)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

// Verify checks the SHA-256 hash chain across audit.jsonl.1 and audit.jsonl.
// Legacy entries without hash fields are skipped for backward compatibility.
func (a *AuditLogger) Verify() (bool, int, string) {
	if a == nil {
		return true, 0, ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dist != nil && a.dist.Redis() != nil {
		if entries, ok := a.sharedEntriesLocked(); ok {
			return verifyAuditEntries(entries)
		}
	}
	if a.path == "" {
		return true, 0, ""
	}
	expected := ""
	hashed := 0
	ok := true
	msg := ""
	broken := false
	verify := func(e AuditEntry) bool {
		if e.Hash == "" {
			return true
		}
		if broken {
			return false
		}
		if e.PrevHash != expected {
			ok = false
			msg = fmt.Sprintf("条目 id=%d 的 prevHash 与上一条 hash 不一致（链断裂）", e.ID)
			broken = true
			return false
		}
		if auditHash(e.PrevHash, e) != e.Hash {
			ok = false
			msg = fmt.Sprintf("条目 id=%d 的 hash 校验失败（内容被篡改）", e.ID)
			broken = true
			return false
		}
		expected = e.Hash
		hashed++
		return true
	}
	readAuditFile(a.path+".1", verify)
	if !broken {
		readAuditFile(a.path, verify)
	}
	return ok, hashed, msg
}

// verifyAuditEntries validates a slice of audit entries oldest-first against their hash chain.
func verifyAuditEntries(entries []AuditEntry) (bool, int, string) {
	expected := ""
	hashed := 0
	for i, e := range entries {
		if e.Hash == "" {
			continue
		}
		if i > 0 && e.PrevHash != expected {
			return false, hashed, fmt.Sprintf("条目 id=%d 的 prevHash 与上一条 hash 不一致（链断裂）", e.ID)
		}
		if auditHash(e.PrevHash, e) != e.Hash {
			return false, hashed, fmt.Sprintf("条目 id=%d 的 hash 校验失败（内容被篡改）", e.ID)
		}
		expected = e.Hash
		hashed++
	}
	return true, hashed, ""
}
