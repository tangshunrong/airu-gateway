package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// UsageLedgerRecord is one billable usage observation recorded per request.
type UsageLedgerRecord struct {
	Time                  int64
	KeyID                 string
	KeyName               string
	Team                  string
	Org                   string
	Model                 string
	Requests              int64
	PromptTokens          int
	CompletionTokens      int
	CachedTokens          int
	AudioPromptTokens     int
	AudioCompletionTokens int
	Images                int
	CostUsd               float64
	Breakdown             costBreakdown
	Estimated             bool
}

type ledgerEntry struct {
	Month                 string  `json:"month"`
	Day                   string  `json:"day,omitempty"`
	Hour                  string  `json:"hour,omitempty"`
	KeyID                 string  `json:"keyId"`
	KeyName               string  `json:"keyName,omitempty"`
	Team                  string  `json:"team,omitempty"`
	Org                   string  `json:"org,omitempty"`
	Model                 string  `json:"model"`
	Requests              int64   `json:"requests"`
	PromptTokens          int64   `json:"promptTokens"`
	CompletionTokens      int64   `json:"completionTokens"`
	CachedTokens          int64   `json:"cachedTokens"`
	AudioPromptTokens     int64   `json:"audioPromptTokens"`
	AudioCompletionTokens int64   `json:"audioCompletionTokens"`
	Images                int64   `json:"images"`
	InputCost             float64 `json:"inputCost"`
	CachedCost            float64 `json:"cachedCost"`
	AudioInputCost        float64 `json:"audioInputCost"`
	AudioOutputCost       float64 `json:"audioOutputCost"`
	ImageCost             float64 `json:"imageCost"`
	CostUsd               float64 `json:"costUsd"`
	EstimatedRequests     int64   `json:"estimatedRequests"`
	LastAt                int64   `json:"lastAt"`
}

type ledgerFile struct {
	Version int                     `json:"version"`
	Entries map[string]*ledgerEntry `json:"entries"`
	Hourly  map[string]*ledgerEntry `json:"hourly,omitempty"`
}

// UsageLedger persists monthly per-key/per-model usage and itemized cost to <dataDir>/usage-ledger.json.
type UsageLedger struct {
	mu        sync.Mutex
	path      string
	entries   map[string]*ledgerEntry
	hourly    map[string]*ledgerEntry
	maxMonths int
	dirty     bool
	saveTimer *time.Timer
	closed    bool
	saveDelay time.Duration
	dist      *DistributedStore
}

// SetDistributed enables Redis-backed shared ledger storage across replicas.
func (l *UsageLedger) SetDistributed(ds *DistributedStore) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.dist = ds
	l.mu.Unlock()
}

func NewUsageLedger(dataDir string) *UsageLedger {
	l := &UsageLedger{entries: map[string]*ledgerEntry{}, hourly: map[string]*ledgerEntry{}, maxMonths: 120, saveDelay: time.Second}
	if strings.TrimSpace(dataDir) != "" {
		l.path = filepath.Join(dataDir, "usage-ledger.json")
		l.load()
	}
	return l
}

func (l *UsageLedger) load() {
	if l == nil || l.path == "" {
		return
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		return
	}
	var f ledgerFile
	if json.Unmarshal(data, &f) != nil || f.Entries == nil {
		return
	}
	l.entries = f.Entries
	if f.Hourly != nil {
		l.hourly = f.Hourly
	}
}

// SetMaxMonths sets how many recent months of monthly ledger aggregates are retained.
func (l *UsageLedger) SetMaxMonths(n int) {
	if l == nil || n < 1 {
		return
	}
	if n > 120 {
		n = 120
	}
	l.mu.Lock()
	l.maxMonths = n
	l.mu.Unlock()
}

func ledgerEntryKey(month, keyID, model string) string {
	return month + "\x00" + keyID + "\x00" + model
}

func (l *UsageLedger) markDirtyLocked() {
	if l.path == "" || l.closed {
		return
	}
	l.dirty = true
	if l.saveTimer != nil {
		return
	}
	delay := l.saveDelay
	if delay <= 0 {
		delay = time.Second
	}
	l.saveTimer = time.AfterFunc(delay, func() {
		l.mu.Lock()
		l.saveTimer = nil
		if l.dirty && !l.closed {
			_ = l.saveLocked()
		}
		l.mu.Unlock()
	})
}

func (l *UsageLedger) saveLocked() error {
	if l.path == "" {
		l.dirty = false
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o750); err != nil {
		return err
	}
	// Retain configured number of recent months (default 120).
	maxMonths := l.maxMonths
	if maxMonths < 1 {
		maxMonths = 120
	}
	months := map[string]bool{}
	for _, e := range l.entries {
		months[e.Month] = true
	}
	if len(months) > maxMonths {
		list := make([]string, 0, len(months))
		for m := range months {
			list = append(list, m)
		}
		sort.Strings(list)
		cutoff := list[len(list)-maxMonths]
		for k, e := range l.entries {
			if e.Month < cutoff {
				delete(l.entries, k)
			}
		}
	}
	// Hourly detail is retained for 90 days.
	hourCutoff := time.Now().Add(-90 * 24 * time.Hour).Format("2006-01-02T15")
	for k, e := range l.hourly {
		if e.Hour != "" && e.Hour < hourCutoff {
			delete(l.hourly, k)
		}
	}
	f := ledgerFile{Version: 2, Entries: l.entries, Hourly: l.hourly}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := l.path + ".tmp-" + fmt.Sprintf("%d", time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, l.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(l.path, 0o600)
	l.dirty = false
	return nil
}

func (l *UsageLedger) Flush() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.saveTimer != nil {
		l.saveTimer.Stop()
		l.saveTimer = nil
	}
	if l.dirty {
		return l.saveLocked()
	}
	return nil
}

func (l *UsageLedger) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	if l.saveTimer != nil {
		l.saveTimer.Stop()
		l.saveTimer = nil
	}
	if l.dirty {
		_ = l.saveLocked()
	}
	l.closed = true
	l.mu.Unlock()
}

// Add accumulates a usage record into the monthly and hourly ledgers.
func (l *UsageLedger) Add(rec UsageLedgerRecord) {
	if l == nil || rec.KeyID == "" {
		return
	}
	now := rec.Time
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	t := time.UnixMilli(now).In(time.Local)
	month := t.Format("2006-01")
	day := t.Format("2006-01-02")
	hour := t.Format("2006-01-02T15")
	if rec.Requests <= 0 {
		rec.Requests = 1
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	apply := func(e *ledgerEntry) {
		if rec.KeyName != "" {
			e.KeyName = rec.KeyName
		}
		if rec.Team != "" {
			e.Team = rec.Team
		}
		if rec.Org != "" {
			e.Org = rec.Org
		}
		e.Requests += rec.Requests
		e.PromptTokens += int64(maxInt(0, rec.PromptTokens))
		e.CompletionTokens += int64(maxInt(0, rec.CompletionTokens))
		e.CachedTokens += int64(maxInt(0, rec.CachedTokens))
		e.AudioPromptTokens += int64(maxInt(0, rec.AudioPromptTokens))
		e.AudioCompletionTokens += int64(maxInt(0, rec.AudioCompletionTokens))
		e.Images += int64(maxInt(0, rec.Images))
		e.InputCost += rec.Breakdown.InputCost
		e.CachedCost += rec.Breakdown.CachedCost
		e.AudioInputCost += rec.Breakdown.AudioInputCost
		e.AudioOutputCost += rec.Breakdown.AudioOutputCost
		e.ImageCost += rec.Breakdown.ImageCost
		e.CostUsd += rec.CostUsd
		if rec.Estimated {
			e.EstimatedRequests++
		}
		e.LastAt = now
	}
	mk := ledgerEntryKey(month, rec.KeyID, rec.Model)
	me := l.entries[mk]
	if me == nil {
		me = &ledgerEntry{Month: month, KeyID: rec.KeyID, Model: rec.Model}
		l.entries[mk] = me
	}
	apply(me)
	hk := "hour\x00" + hour + "\x00" + rec.KeyID + "\x00" + rec.Model
	he := l.hourly[hk]
	if he == nil {
		he = &ledgerEntry{Month: month, Day: day, Hour: hour, KeyID: rec.KeyID, Model: rec.Model}
		l.hourly[hk] = he
	}
	apply(he)
	l.addDistributedLocked(rec, month, day, hour)
	l.markDirtyLocked()
}

func ledgerDistEntryKey(keyID, model string) string { return keyID + "\x00" + model }

// addDistributedLocked mirrors one usage record into Redis hashes (best effort; local ledger remains authoritative fallback).
func (l *UsageLedger) addDistributedLocked(rec UsageLedgerRecord, month, day, hour string) {
	if l.dist == nil || l.dist.Redis() == nil {
		return
	}
	rc := l.dist.Redis()
	ek := ledgerDistEntryKey(rec.KeyID, rec.Model)
	failed := false
	note := func(err error) {
		if err != nil && !failed {
			failed = true
			l.dist.recordError()
		}
	}
	apply := func(hash, prefix string, hourBucket string) {
		// metadata
		if rec.KeyName != "" {
			note(rc.HSet(hash, ek+"\x00meta:keyName", rec.KeyName))
		}
		if rec.Team != "" {
			note(rc.HSet(hash, ek+"\x00meta:team", rec.Team))
		}
		if rec.Org != "" {
			note(rc.HSet(hash, ek+"\x00meta:org", rec.Org))
		}
		if hourBucket != "" {
			note(rc.HSet(hash, ek+"\x00meta:hour", hourBucket))
		}
		ints := map[string]int64{
			"requests": rec.Requests, "promptTokens": int64(maxInt(0, rec.PromptTokens)), "completionTokens": int64(maxInt(0, rec.CompletionTokens)),
			"cachedTokens": int64(maxInt(0, rec.CachedTokens)), "audioPromptTokens": int64(maxInt(0, rec.AudioPromptTokens)),
			"audioCompletionTokens": int64(maxInt(0, rec.AudioCompletionTokens)), "images": int64(maxInt(0, rec.Images)),
			"estimatedRequests": func() int64 {
				if rec.Estimated {
					return 1
				}
				return 0
			}(),
		}
		for name, val := range ints {
			if val == 0 {
				continue
			}
			_, err := rc.HIncrBy(hash, ek+"\x00"+name, val)
			note(err)
		}
		floats := map[string]float64{
			"inputCost": rec.Breakdown.InputCost, "cachedCost": rec.Breakdown.CachedCost,
			"audioInputCost": rec.Breakdown.AudioInputCost, "audioOutputCost": rec.Breakdown.AudioOutputCost,
			"imageCost": rec.Breakdown.ImageCost, "costUsd": rec.CostUsd,
		}
		for name, val := range floats {
			if val == 0 {
				continue
			}
			_, err := rc.HIncrByFloat(hash, ek+"\x00"+name, val)
			note(err)
		}
		now := rec.Time
		if now == 0 {
			now = time.Now().UnixMilli()
		}
		note(rc.HSet(hash, ek+"\x00lastAt", strconv.FormatInt(now, 10)))
		_ = rc.SAdd(l.dist.Key(prefix+"ledger:index"), recMonthOrHour(prefix, month, hourBucket))
		// TTL: hourly hashes kept 90 days; monthly hashes kept according to maxMonths (at least 400 days).
		if hourBucket != "" {
			note(rc.Expire(hash, 90*24*3600))
		} else {
			months := l.maxMonths
			if months < 13 {
				months = 13
			}
			note(rc.Expire(hash, int64(months)*32*24*3600))
		}
	}
	apply(l.dist.Key("ledger", "m", month), "m:", "")
	if hour != "" {
		apply(l.dist.Key("ledger", "h", hour), "h:", hour)
	}
}

func recMonthOrHour(prefix, month, hourBucket string) string {
	if prefix == "h:" {
		return hourBucket
	}
	return month
}

// readDistributedHash parses a Redis ledger hash into entries. Returns (entries, true) when Read succeeded.
func (l *UsageLedger) readDistributedHashLocked(hashKey, month, day, hour string) (map[string]*ledgerEntry, bool) {
	if l.dist == nil || l.dist.Redis() == nil {
		return nil, false
	}
	flat, err := l.dist.Redis().HGetAll(hashKey)
	if err != nil {
		l.dist.recordError()
		return nil, false
	}
	out := map[string]*ledgerEntry{}
	get := func(ek string) *ledgerEntry {
		e := out[ek]
		if e == nil {
			parts := strings.SplitN(ek, "\x00", 2)
			keyID, model := ek, ""
			if len(parts) == 2 {
				keyID, model = parts[0], parts[1]
			}
			e = &ledgerEntry{Month: month, Day: day, Hour: hour, KeyID: keyID, Model: model}
			out[ek] = e
		}
		return e
	}
	for field, raw := range flat {
		i := strings.LastIndexByte(field, 0)
		if i <= 0 {
			continue
		}
		ek, metric := field[:i], field[i+1:]
		e := get(ek)
		val := string(raw)
		switch metric {
		case "meta:keyName":
			e.KeyName = val
		case "meta:team":
			e.Team = val
		case "meta:org":
			e.Org = val
		case "meta:hour":
			e.Hour = val
		case "meta:day":
			e.Day = val
		case "requests":
			e.Requests, _ = strconv.ParseInt(val, 10, 64)
		case "promptTokens":
			e.PromptTokens, _ = strconv.ParseInt(val, 10, 64)
		case "completionTokens":
			e.CompletionTokens, _ = strconv.ParseInt(val, 10, 64)
		case "cachedTokens":
			e.CachedTokens, _ = strconv.ParseInt(val, 10, 64)
		case "audioPromptTokens":
			e.AudioPromptTokens, _ = strconv.ParseInt(val, 10, 64)
		case "audioCompletionTokens":
			e.AudioCompletionTokens, _ = strconv.ParseInt(val, 10, 64)
		case "images":
			e.Images, _ = strconv.ParseInt(val, 10, 64)
		case "estimatedRequests":
			e.EstimatedRequests, _ = strconv.ParseInt(val, 10, 64)
		case "inputCost":
			e.InputCost, _ = strconv.ParseFloat(val, 64)
		case "cachedCost":
			e.CachedCost, _ = strconv.ParseFloat(val, 64)
		case "audioInputCost":
			e.AudioInputCost, _ = strconv.ParseFloat(val, 64)
		case "audioOutputCost":
			e.AudioOutputCost, _ = strconv.ParseFloat(val, 64)
		case "imageCost":
			e.ImageCost, _ = strconv.ParseFloat(val, 64)
		case "costUsd":
			e.CostUsd, _ = strconv.ParseFloat(val, 64)
		case "lastAt":
			e.LastAt, _ = strconv.ParseInt(val, 10, 64)
		}
	}
	return out, true
}

func (l *UsageLedger) distIndexLocked(prefix string) []string {
	if l.dist == nil || l.dist.Redis() == nil {
		return nil
	}
	arr, err := l.dist.Redis().SMembers(l.dist.Key(prefix + "ledger:index"))
	if err != nil {
		l.dist.recordError()
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, b := range arr {
		if s := strings.TrimSpace(string(b)); s != "" {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// MonthEntries returns ledger entries for a month (empty month = current month), optionally filtered by org/team.
func (l *UsageLedger) MonthEntries(month, org, team string) []*ledgerEntry {
	if l == nil {
		return nil
	}
	if strings.TrimSpace(month) == "" {
		month = time.Now().Format("2006-01")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []*ledgerEntry{}
	src := l.entries
	if l.dist != nil && l.dist.Redis() != nil {
		if distEntries, ok := l.readDistributedHashLocked(l.dist.Key("ledger", "m", month), month, "", ""); ok && len(distEntries) > 0 {
			src = distEntries
		}
	}
	for _, e := range src {
		if e.Month != month {
			continue
		}
		if org != "" && e.Org != org {
			continue
		}
		if team != "" && e.Team != team {
			continue
		}
		cp := *e
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Org != out[j].Org {
			return out[i].Org < out[j].Org
		}
		if out[i].Team != out[j].Team {
			return out[i].Team < out[j].Team
		}
		if out[i].KeyID != out[j].KeyID {
			return out[i].KeyID < out[j].KeyID
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// Months returns months that have ledger data, sorted ascending.
func (l *UsageLedger) Months() []string {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	set := map[string]bool{}
	if l.dist != nil && l.dist.Redis() != nil {
		// In multi-replica shared mode the index is authoritative; fall back to local data when empty/unavailable.
		for _, m := range l.distIndexLocked("m:") {
			set[m] = true
		}
	}
	if len(set) == 0 {
		for _, e := range l.entries {
			set[e.Month] = true
		}
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// ---------------- invoices ----------------

// InvoiceLine is one billable line item in an invoice.
type InvoiceLine struct {
	Org                   string  `json:"org,omitempty"`
	Team                  string  `json:"team,omitempty"`
	KeyID                 string  `json:"keyId"`
	KeyName               string  `json:"keyName,omitempty"`
	Model                 string  `json:"model"`
	Requests              int64   `json:"requests"`
	PromptTokens          int64   `json:"promptTokens"`
	CompletionTokens      int64   `json:"completionTokens"`
	CachedTokens          int64   `json:"cachedTokens"`
	AudioPromptTokens     int64   `json:"audioPromptTokens"`
	AudioCompletionTokens int64   `json:"audioCompletionTokens"`
	Images                int64   `json:"images"`
	InputCost             float64 `json:"inputCost"`
	CachedCost            float64 `json:"cachedCost"`
	AudioInputCost        float64 `json:"audioInputCost"`
	AudioOutputCost       float64 `json:"audioOutputCost"`
	ImageCost             float64 `json:"imageCost"`
	CostUsd               float64 `json:"costUsd"`
	EstimatedRequests     int64   `json:"estimatedRequests"`
}

// Invoice is a monthly settlement document (open draft or closed immutable snapshot).
type Invoice struct {
	ID             string         `json:"id"`
	Month          string         `json:"month"`
	Org            string         `json:"org,omitempty"`
	Currency       string         `json:"currency"`
	Status         string         `json:"status"` // open | closed
	GeneratedAt    int64          `json:"generatedAt"`
	ClosedAt       int64          `json:"closedAt,omitempty"`
	Lines          []InvoiceLine  `json:"lines"`
	Subtotal       float64        `json:"subtotal"`
	TaxRatePercent float64        `json:"taxRatePercent"`
	TaxUsd         float64        `json:"taxUsd"`
	Total          float64        `json:"total"`
	Push           map[string]any `json:"push,omitempty"`
	Totals         map[string]any `json:"totals,omitempty"`
}

func validBillingMonth(month string) bool {
	if len(month) != 7 {
		return false
	}
	if month[4] != '-' {
		return false
	}
	for i, r := range month {
		if i == 4 {
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	m := int(month[5]-'0')*10 + int(month[6]-'0')
	return m >= 1 && m <= 12
}

func buildInvoice(month, org, currency string, entries []*ledgerEntry, taxRate float64, prefix string, status string, now int64) *Invoice {
	if currency == "" {
		currency = "USD"
	}
	if prefix == "" {
		prefix = "INV"
	}
	id := prefix + "-" + strings.ReplaceAll(month, "-", "")
	if org != "" {
		sum := sha256.Sum256([]byte(org))
		id += "-" + hex.EncodeToString(sum[:3])
	}
	inv := &Invoice{ID: id, Month: month, Org: org, Currency: currency, Status: status, GeneratedAt: now, Lines: []InvoiceLine{}, TaxRatePercent: taxRate}
	var reqs, prompt, completion, cached, audioIn, audioOut, images, est int64
	for _, e := range entries {
		line := InvoiceLine{
			Org: e.Org, Team: e.Team, KeyID: e.KeyID, KeyName: e.KeyName, Model: e.Model,
			Requests: e.Requests, PromptTokens: e.PromptTokens, CompletionTokens: e.CompletionTokens,
			CachedTokens: e.CachedTokens, AudioPromptTokens: e.AudioPromptTokens, AudioCompletionTokens: e.AudioCompletionTokens,
			Images: e.Images, InputCost: e.InputCost, CachedCost: e.CachedCost, AudioInputCost: e.AudioInputCost,
			AudioOutputCost: e.AudioOutputCost, ImageCost: e.ImageCost, CostUsd: e.CostUsd, EstimatedRequests: e.EstimatedRequests,
		}
		inv.Lines = append(inv.Lines, line)
		inv.Subtotal += e.CostUsd
		reqs += e.Requests
		prompt += e.PromptTokens
		completion += e.CompletionTokens
		cached += e.CachedTokens
		audioIn += e.AudioPromptTokens
		audioOut += e.AudioCompletionTokens
		images += e.Images
		est += e.EstimatedRequests
	}
	inv.Subtotal = round6(inv.Subtotal)
	inv.TaxUsd = round6(inv.Subtotal * taxRate / 100)
	inv.Total = round6(inv.Subtotal + inv.TaxUsd)
	inv.Totals = map[string]any{
		"requests": reqs, "promptTokens": prompt, "completionTokens": completion, "cachedTokens": cached,
		"audioPromptTokens": audioIn, "audioCompletionTokens": audioOut, "images": images, "estimatedRequests": est,
	}
	return inv
}

func round6(v float64) float64 {
	return float64(int64(v*1e6+0.5)) / 1e6
}

func (g *Gateway) invoiceDir() string {
	if g == nil || strings.TrimSpace(g.DataDir) == "" {
		return ""
	}
	return filepath.Join(g.DataDir, "invoices")
}

func (g *Gateway) invoicePath(inv *Invoice) string {
	dir := g.invoiceDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, inv.ID+".json")
}

func (g *Gateway) saveInvoice(inv *Invoice) error {
	path := g.invoicePath(inv)
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp-" + fmt.Sprintf("%d", time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (g *Gateway) listClosedInvoices(org string) []map[string]any {
	out := []map[string]any{}
	dir := g.invoiceDir()
	if dir == "" {
		return out
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		var inv Invoice
		if json.Unmarshal(data, &inv) != nil || inv.ID == "" {
			continue
		}
		if org != "" && inv.Org != org {
			continue
		}
		out = append(out, map[string]any{
			"id": inv.ID, "month": inv.Month, "org": inv.Org, "currency": inv.Currency, "status": inv.Status,
			"closedAt": inv.ClosedAt, "subtotal": inv.Subtotal, "taxUsd": inv.TaxUsd, "total": inv.Total,
			"lines": len(inv.Lines),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		mi, _ := out[i]["month"].(string)
		mj, _ := out[j]["month"].(string)
		return mi > mj
	})
	return out
}

func (g *Gateway) loadClosedInvoice(month, org string) *Invoice {
	dir := g.invoiceDir()
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		var inv Invoice
		if json.Unmarshal(data, &inv) != nil {
			continue
		}
		if inv.Month == month && inv.Org == org && inv.Status == "closed" {
			return &inv
		}
	}
	return nil
}

// buildCurrentInvoice builds an invoice from ledger data for month (empty = current month).
func (g *Gateway) buildCurrentInvoice(month, org string, cfg *config.Config) *Invoice {
	if strings.TrimSpace(month) == "" {
		month = time.Now().Format("2006-01")
	}
	currency, prefix := "USD", "INV"
	tax := 0.0
	if cfg != nil {
		currency, prefix, tax = cfg.Billing.Currency, cfg.Billing.InvoicePrefix, cfg.Billing.TaxRatePercent
	}
	entries := []*ledgerEntry{}
	if g != nil && g.ledger != nil {
		entries = g.ledger.MonthEntries(month, org, "")
	}
	return buildInvoice(month, org, currency, entries, tax, prefix, "open", time.Now().UnixMilli())
}

// pushBillingWebhook posts an event payload to billing.webhook with optional HMAC signature.
func pushBillingWebhook(ctx context.Context, cfg config.BillingConfig, event string, payload any) map[string]any {
	result := map[string]any{"ok": false, "event": event, "at": time.Now().UnixMilli()}
	w := cfg.Webhook
	if !w.Enabled || strings.TrimSpace(w.URL) == "" {
		result["error"] = "billing.webhook 未启用"
		return result
	}
	body, err := json.Marshal(payload)
	if err != nil {
		result["error"] = err.Error()
		return result
	}
	timeout := time.Duration(w.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, w.URL, strings.NewReader(string(body)))
	if err != nil {
		result["error"] = err.Error()
		return result
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "airu-billing/1")
	req.Header.Set("X-Airu-Event", event)
	for k, v := range w.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	if w.Secret != "" {
		mac := hmac.New(sha256.New, []byte(w.Secret))
		mac.Write(body)
		req.Header.Set("X-Airu-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		result["error"] = err.Error()
		return result
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	result["status"] = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		result["ok"] = true
	} else {
		result["error"] = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return result
}

// UsageBucket is one aggregated time bucket in a usage series.
type UsageBucket struct {
	Bucket                string  `json:"bucket"`
	Requests              int64   `json:"requests"`
	PromptTokens          int64   `json:"promptTokens"`
	CompletionTokens      int64   `json:"completionTokens"`
	CachedTokens          int64   `json:"cachedTokens"`
	AudioPromptTokens     int64   `json:"audioPromptTokens"`
	AudioCompletionTokens int64   `json:"audioCompletionTokens"`
	Images                int64   `json:"images"`
	InputCost             float64 `json:"inputCost"`
	CachedCost            float64 `json:"cachedCost"`
	AudioInputCost        float64 `json:"audioInputCost"`
	AudioOutputCost       float64 `json:"audioOutputCost"`
	ImageCost             float64 `json:"imageCost"`
	CostUsd               float64 `json:"costUsd"`
	EstimatedRequests     int64   `json:"estimatedRequests"`
}

// UsageSeries aggregates ledger data into hour/day/month buckets within [fromMs, toMs] with optional filters.
func (l *UsageLedger) UsageSeries(fromMs, toMs int64, granularity, org, team, model, keyID string) []UsageBucket {
	if l == nil {
		return []UsageBucket{}
	}
	if granularity != "day" && granularity != "month" {
		granularity = "hour"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var source map[string]*ledgerEntry
	if l.dist != nil && l.dist.Redis() != nil {
		distSource := map[string]*ledgerEntry{}
		distOK := false
		if granularity == "month" {
			for _, m := range l.distIndexLocked("m:") {
				if entries, ok := l.readDistributedHashLocked(l.dist.Key("ledger", "m", m), m, "", ""); ok {
					distOK = true
					for _, e := range entries {
						distSource["m\x00"+m+"\x00"+ledgerDistEntryKey(e.KeyID, e.Model)] = e
					}
				}
			}
		} else {
			hours := l.distIndexLocked("h:")
			// Pre-filter hour buckets by query range to avoid reading the full 90-day history.
			filteredHours := make([]string, 0, len(hours))
			for _, hr := range hours {
				tm, err := time.ParseInLocation("2006-01-02T15", hr, time.Local)
				if err != nil {
					continue
				}
				ms := tm.UnixMilli()
				end := ms + int64(time.Hour/time.Millisecond)
				if (fromMs > 0 && end <= fromMs) || (toMs > 0 && ms > toMs) {
					continue
				}
				filteredHours = append(filteredHours, hr)
			}
			for _, hr := range filteredHours {
				day := hr[:minInt(len(hr), 10)]
				month := hr[:minInt(len(hr), 7)]
				if entries, ok := l.readDistributedHashLocked(l.dist.Key("ledger", "h", hr), month, day, hr); ok {
					distOK = true
					for _, e := range entries {
						distSource["h\x00"+hr+"\x00"+ledgerDistEntryKey(e.KeyID, e.Model)] = e
					}
				}
			}
		}
		if distOK && len(distSource) > 0 {
			source = distSource
		}
	}
	if source == nil {
		if granularity == "month" {
			source = l.entries
		} else {
			source = l.hourly
		}
	}
	byBucket := map[string]*UsageBucket{}
	ensure := func(b string) *UsageBucket {
		u := byBucket[b]
		if u == nil {
			u = &UsageBucket{Bucket: b}
			byBucket[b] = u
		}
		return u
	}
	for _, e := range source {
		if e == nil {
			continue
		}
		if org != "" && e.Org != org {
			continue
		}
		if team != "" && e.Team != team {
			continue
		}
		if model != "" && e.Model != model {
			continue
		}
		if keyID != "" && e.KeyID != keyID {
			continue
		}
		var bucket string
		if granularity == "month" {
			bucket = e.Month
		} else if granularity == "day" {
			if e.Day != "" {
				bucket = e.Day
			} else {
				continue
			}
		} else {
			if e.Hour != "" {
				bucket = e.Hour
			} else {
				continue
			}
		}
		if granularity == "month" {
			monthStart, err := time.ParseInLocation("2006-01", e.Month, time.Local)
			if err == nil {
				ms := monthStart.UnixMilli()
				end := monthStart.AddDate(0, 1, 0).UnixMilli()
				if (fromMs > 0 && end <= fromMs) || (toMs > 0 && ms > toMs) {
					continue
				}
			}
		} else {
			layout := "2006-01-02"
			span := int64(24 * time.Hour / time.Millisecond)
			if granularity == "hour" {
				layout = "2006-01-02T15"
				span = int64(time.Hour / time.Millisecond)
			}
			tm, err := time.ParseInLocation(layout, bucket, time.Local)
			if err == nil {
				ms := tm.UnixMilli()
				end := ms + span
				if (fromMs > 0 && end <= fromMs) || (toMs > 0 && ms > toMs) {
					continue
				}
			}
		}
		u := ensure(bucket)
		u.Requests += e.Requests
		u.PromptTokens += e.PromptTokens
		u.CompletionTokens += e.CompletionTokens
		u.CachedTokens += e.CachedTokens
		u.AudioPromptTokens += e.AudioPromptTokens
		u.AudioCompletionTokens += e.AudioCompletionTokens
		u.Images += e.Images
		u.InputCost += e.InputCost
		u.CachedCost += e.CachedCost
		u.AudioInputCost += e.AudioInputCost
		u.AudioOutputCost += e.AudioOutputCost
		u.ImageCost += e.ImageCost
		u.CostUsd += e.CostUsd
		u.EstimatedRequests += e.EstimatedRequests
	}
	out := make([]UsageBucket, 0, len(byBucket))
	for _, u := range byBucket {
		u.InputCost = round6(u.InputCost)
		u.CachedCost = round6(u.CachedCost)
		u.AudioInputCost = round6(u.AudioInputCost)
		u.AudioOutputCost = round6(u.AudioOutputCost)
		u.ImageCost = round6(u.ImageCost)
		u.CostUsd = round6(u.CostUsd)
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bucket < out[j].Bucket })
	return out
}
