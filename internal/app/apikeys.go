package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/secretbox"
)

const apiKeysFile = "api-keys.json"

const (
	apiKeySecretPrefix = "airu_"
	apiKeyPrefixLen    = len(apiKeySecretPrefix) + 8 // "airu_" + first 8 hex chars
)

const apiKeyExpiryWarnMs = int64(7 * 24 * 3600 * 1000)

// APIKeyRateLimit overrides per-key rate/quota limits for a gateway API key.
// Nil fields inherit the corresponding rateLimit.*PerKey value; 0 means unlimited.
type APIKeyRateLimit struct {
	Rpm              *float64 `json:"rpm,omitempty"`
	Tpm              *float64 `json:"tpm,omitempty"`
	Concurrency      *float64 `json:"concurrency,omitempty"`
	DailyRequests    *float64 `json:"dailyRequests,omitempty"`
	DailyTokens      *float64 `json:"dailyTokens,omitempty"`
	MonthlyRequests  *float64 `json:"monthlyRequests,omitempty"`
	MonthlyTokens    *float64 `json:"monthlyTokens,omitempty"`
	BudgetUsd        *float64 `json:"budgetUsd,omitempty"` // lifetime spend cap in USD (independent of rateLimit.enabled)
	DailyBudgetUsd   *float64 `json:"dailyBudgetUsd,omitempty"`
	MonthlyBudgetUsd *float64 `json:"monthlyBudgetUsd,omitempty"`
}

// APIKeyRecord is the public metadata of a gateway-issued API key (never includes the secret/hash).
type APIKeyRecord struct {
	ID                    string            `json:"id"`
	Name                  string            `json:"name"`
	Prefix                string            `json:"prefix"`
	Last4                 string            `json:"last4"`
	Note                  string            `json:"note,omitempty"`
	Team                  string            `json:"team,omitempty"`
	Org                   string            `json:"org,omitempty"`
	CreatedAt             int64             `json:"createdAt"`
	CreatedBy             string            `json:"createdBy,omitempty"`
	ExpiresAt             int64             `json:"expiresAt,omitempty"`
	RevokedAt             int64             `json:"revokedAt,omitempty"`
	LastUsedAt            int64             `json:"lastUsedAt,omitempty"`
	LastRotatedAt         int64             `json:"lastRotatedAt,omitempty"`
	Models                []string          `json:"models,omitempty"`
	OffPeakModels         []string          `json:"offPeakModels,omitempty"`
	RateLimit             *APIKeyRateLimit  `json:"rateLimit,omitempty"`
	UpstreamCredentialIDs []string          `json:"upstreamCredentialIds,omitempty"`
	UpstreamCredentials   map[string]string `json:"-"` // internal only (never serialized to API/UI)
	Requests              int64             `json:"requests"`
	Tokens                int64             `json:"tokens"`
	PromptTokens          int64             `json:"promptTokens"`
	CompletionTokens      int64             `json:"completionTokens"`
	CostUsd               float64           `json:"costUsd"`
	DailyCostUsd          float64           `json:"dailyCostUsd"`
	MonthlyCostUsd        float64           `json:"monthlyCostUsd"`
	Errors                int64             `json:"errors"`
	ExpiringSoon          bool              `json:"expiringSoon,omitempty"`
	Active                bool              `json:"active"`
}

type apiKeyStored struct {
	ID                  string            `json:"id"`
	Name                string            `json:"name"`
	Prefix              string            `json:"prefix"`
	Last4               string            `json:"last4"`
	Note                string            `json:"note,omitempty"`
	Team                string            `json:"team,omitempty"`
	Org                 string            `json:"org,omitempty"`
	Hash                string            `json:"hash"`
	CreatedAt           int64             `json:"createdAt"`
	CreatedBy           string            `json:"createdBy,omitempty"`
	ExpiresAt           int64             `json:"expiresAt,omitempty"`
	RevokedAt           int64             `json:"revokedAt,omitempty"`
	LastUsedAt          int64             `json:"lastUsedAt,omitempty"`
	LastRotatedAt       int64             `json:"lastRotatedAt,omitempty"`
	Models              []string          `json:"models,omitempty"`
	OffPeakModels       []string          `json:"offPeakModels,omitempty"`
	RateLimit           *APIKeyRateLimit  `json:"rateLimit,omitempty"`
	UpstreamCredentials map[string]string `json:"upstreamCredentials,omitempty"`
	Requests            int64             `json:"requests,omitempty"`
	Tokens              int64             `json:"tokens,omitempty"`
	PromptTokens        int64             `json:"promptTokens,omitempty"`
	CompletionTokens    int64             `json:"completionTokens,omitempty"`
	CostUsd             float64           `json:"costUsd,omitempty"`
	DayKey              string            `json:"dayKey,omitempty"`
	MonthKey            string            `json:"monthKey,omitempty"`
	DailyCostUsd        float64           `json:"dailyCostUsd,omitempty"`
	MonthlyCostUsd      float64           `json:"monthlyCostUsd,omitempty"`
	Errors              int64             `json:"errors,omitempty"`
}

type apiKeysFileFormat struct {
	Version int            `json:"version"`
	Keys    []apiKeyStored `json:"keys"`
}

// APIKeyCreateOptions groups all fields accepted when issuing a key.
type APIKeyCreateOptions struct {
	Name                string
	Note                string
	ExpiresAt           int64
	CreatedBy           string
	Team                string
	Org                 string
	Models              []string
	OffPeakModels       []string
	RateLimit           *APIKeyRateLimit
	UpstreamCredentials map[string]string
}

// APIKeyUpdateOptions groups editable metadata for an existing API key.
// Rate limits, organization and upstream credentials are preserved.
type APIKeyUpdateOptions struct {
	Name          string
	Note          string
	Team          string
	ExpiresAt     int64
	Models        []string
	OffPeakModels []string
}

// APIKeyStore persists gateway-issued API keys (hashed) in <dataDir>/api-keys.json.
type APIKeyStore struct {
	mu         sync.Mutex
	path       string
	keys       []apiKeyStored
	byHash     map[string]int
	dirty      bool
	saveTimer  *time.Timer
	saveDelay  time.Duration
	flushOnUse bool
	loadErr    string
	dist       *DistributedStore
}

// SetDistributed enables Redis-backed shared API key usage statistics across replicas.
func (s *APIKeyStore) SetDistributed(ds *DistributedStore) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.dist = ds
	s.mu.Unlock()
}

// LoadErr returns any decryption/loading error encountered when loading api-keys.json.
func (s *APIKeyStore) LoadErr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

func NewAPIKeyStore(dataDir string) *APIKeyStore {
	s := &APIKeyStore{byHash: map[string]int{}, saveDelay: 2 * time.Second, flushOnUse: true}
	if strings.TrimSpace(dataDir) != "" {
		s.path = filepath.Join(dataDir, apiKeysFile)
	}
	s.load()
	return s
}

func (s *APIKeyStore) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var f apiKeysFileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return
	}
	s.keys = f.Keys
	if s.keys == nil {
		s.keys = []apiKeyStored{}
	}
	for i := range s.keys {
		for upID, val := range s.keys[i].UpstreamCredentials {
			plain, derr := secretbox.OpenString(val)
			if derr != nil {
				s.loadErr = fmt.Sprintf("api-keys.json 中 Key %s 的上游凭据「%s」解密失败：%v", s.keys[i].ID, upID, derr)
				s.keys = nil
				return
			}
			s.keys[i].UpstreamCredentials[upID] = plain
		}
	}
	s.rebuildIndexLocked()
}

func (s *APIKeyStore) rebuildIndexLocked() {
	s.byHash = map[string]int{}
	for i := range s.keys {
		if s.keys[i].Hash != "" {
			s.byHash[s.keys[i].Hash] = i
		}
	}
}

func (s *APIKeyStore) saveLocked() error {
	if s.path == "" {
		s.dirty = false
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return err
	}
	f := apiKeysFileFormat{Version: 1, Keys: s.keys}
	if secretbox.Enabled() {
		sealed := make([]apiKeyStored, len(s.keys))
		for i := range s.keys {
			sealed[i] = s.keys[i]
			if len(s.keys[i].UpstreamCredentials) > 0 {
				creds := make(map[string]string, len(s.keys[i].UpstreamCredentials))
				for k, v := range s.keys[i].UpstreamCredentials {
					sv, serr := secretbox.SealString(v)
					if serr != nil {
						return fmt.Errorf("加密上游凭据失败：%v", serr)
					}
					creds[k] = sv
				}
				sealed[i].UpstreamCredentials = creds
			}
		}
		f.Keys = sealed
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := s.path + ".tmp-" + fmt.Sprintf("%d", time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(s.path, 0o600)
	s.dirty = false
	return nil
}

func (s *APIKeyStore) markDirtyLocked() {
	s.dirty = true
	if !s.flushOnUse || s.saveTimer != nil {
		return
	}
	delay := s.saveDelay
	if delay <= 0 {
		delay = 2 * time.Second
	}
	s.saveTimer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		s.saveTimer = nil
		if s.dirty {
			_ = s.saveLocked()
		}
		s.mu.Unlock()
	})
}

// Flush persists pending usage/lastUsedAt updates immediately.
func (s *APIKeyStore) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveTimer != nil {
		s.saveTimer.Stop()
		s.saveTimer = nil
	}
	if !s.dirty {
		return nil
	}
	return s.saveLocked()
}

func apiKeyHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func apiKeyRandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func cloneRateLimit(r *APIKeyRateLimit) *APIKeyRateLimit {
	if r == nil {
		return nil
	}
	cp := *r
	cpVal := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	cp.Rpm = cpVal(r.Rpm)
	cp.Tpm = cpVal(r.Tpm)
	cp.Concurrency = cpVal(r.Concurrency)
	cp.DailyRequests = cpVal(r.DailyRequests)
	cp.DailyTokens = cpVal(r.DailyTokens)
	cp.MonthlyRequests = cpVal(r.MonthlyRequests)
	cp.MonthlyTokens = cpVal(r.MonthlyTokens)
	cp.BudgetUsd = cpVal(r.BudgetUsd)
	cp.DailyBudgetUsd = cpVal(r.DailyBudgetUsd)
	cp.MonthlyBudgetUsd = cpVal(r.MonthlyBudgetUsd)
	return &cp
}

func normalizeAPIKeyRateLimit(r *APIKeyRateLimit) (*APIKeyRateLimit, error) {
	if r == nil {
		return nil, nil
	}
	cp := cloneRateLimit(r)
	check := func(name string, p **float64) error {
		if *p == nil {
			return nil
		}
		v := **p
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e15 {
			return fmt.Errorf("API Key 限流覆盖字段 %s 无效（必须为非负数且不超过 1e15；0 表示不限）", name)
		}
		return nil
	}
	for _, item := range []struct {
		name string
		p    **float64
	}{
		{"rpm", &cp.Rpm}, {"tpm", &cp.Tpm}, {"concurrency", &cp.Concurrency},
		{"dailyRequests", &cp.DailyRequests}, {"dailyTokens", &cp.DailyTokens},
		{"monthlyRequests", &cp.MonthlyRequests}, {"monthlyTokens", &cp.MonthlyTokens}, {"budgetUsd", &cp.BudgetUsd},
		{"dailyBudgetUsd", &cp.DailyBudgetUsd}, {"monthlyBudgetUsd", &cp.MonthlyBudgetUsd},
	} {
		if err := check(item.name, item.p); err != nil {
			return nil, err
		}
	}
	return cp, nil
}

func normalizeKeyModels(models []string) ([]string, error) {
	if len(models) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(models))
	for _, m := range models {
		name := strings.TrimSpace(m)
		if name == "" || seen[name] {
			continue
		}
		if len([]rune(name)) > 128 || strings.ContainsAny(name, "\r\n\t") {
			return nil, fmt.Errorf("允许的模型名无效：%s", name)
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) > 200 {
		return nil, errors.New("单个 API Key 最多允许 200 个模型")
	}
	return out, nil
}

func normalizeKeyModelLists(models, offPeakModels []string) ([]string, []string, error) {
	allDay, err := normalizeKeyModels(models)
	if err != nil {
		return nil, nil, err
	}
	offPeak, err := normalizeKeyModels(offPeakModels)
	if err != nil {
		return nil, nil, err
	}
	allSet := make(map[string]bool, len(allDay))
	for _, m := range allDay {
		allSet[m] = true
	}
	for _, m := range offPeak {
		if allSet[m] {
			return nil, nil, fmt.Errorf("模型「%s」不能同时出现在全时段与闲时模型列表中", m)
		}
	}
	return allDay, offPeak, nil
}

func normalizeKeyUpstreamCreds(creds map[string]string) (map[string]string, error) {
	if len(creds) == 0 {
		return nil, nil
	}
	if len(creds) > 64 {
		return nil, errors.New("单个 API Key 最多映射 64 个上游凭据")
	}
	out := make(map[string]string, len(creds))
	for upID, secret := range creds {
		id := strings.TrimSpace(upID)
		if id == "" || len(id) > 64 || strings.ContainsAny(id, " \t\r\n/\\") {
			return nil, fmt.Errorf("上游凭据映射的上游 ID 无效：%s", id)
		}
		if secret == "" || len(secret) > 4096 || strings.ContainsAny(secret, "\r\n") {
			return nil, fmt.Errorf("上游「%s」的映射凭据无效（不能为空、超过 4096 字符或包含换行）", id)
		}
		out[id] = secret
	}
	return out, nil
}

func apiKeyPeriodKeys(now int64) (string, string) {
	t := time.UnixMilli(now).In(time.Local)
	return t.Format("2006-01-02"), t.Format("2006-01")
}

func rollKeyPeriods(k *apiKeyStored, now int64) bool {
	day, month := apiKeyPeriodKeys(now)
	changed := false
	if k.DayKey != day {
		k.DayKey = day
		k.DailyCostUsd = 0
		changed = true
	}
	if k.MonthKey != month {
		k.MonthKey = month
		k.MonthlyCostUsd = 0
		changed = true
	}
	return changed
}

func (k *apiKeyStored) view(now int64) APIKeyRecord {
	active := k.RevokedAt == 0 && (k.ExpiresAt == 0 || k.ExpiresAt > now)
	expiring := active && k.ExpiresAt > 0 && k.ExpiresAt-now <= apiKeyExpiryWarnMs
	day, month := apiKeyPeriodKeys(now)
	dailyCost, monthlyCost := 0.0, 0.0
	if k.DayKey == day {
		dailyCost = k.DailyCostUsd
	}
	if k.MonthKey == month {
		monthlyCost = k.MonthlyCostUsd
	}
	out := APIKeyRecord{
		ID: k.ID, Name: k.Name, Prefix: k.Prefix, Last4: k.Last4, Note: k.Note, Team: k.Team, Org: k.Org,
		CreatedAt: k.CreatedAt, CreatedBy: k.CreatedBy, ExpiresAt: k.ExpiresAt,
		RevokedAt: k.RevokedAt, LastUsedAt: k.LastUsedAt, LastRotatedAt: k.LastRotatedAt,
		Models: append([]string(nil), k.Models...), OffPeakModels: append([]string(nil), k.OffPeakModels...), RateLimit: cloneRateLimit(k.RateLimit),
		Requests: k.Requests, Tokens: k.Tokens, PromptTokens: k.PromptTokens, CompletionTokens: k.CompletionTokens,
		CostUsd: k.CostUsd, DailyCostUsd: dailyCost, MonthlyCostUsd: monthlyCost, Errors: k.Errors, ExpiringSoon: expiring, Active: active,
	}
	if len(k.UpstreamCredentials) > 0 {
		ids := make([]string, 0, len(k.UpstreamCredentials))
		creds := make(map[string]string, len(k.UpstreamCredentials))
		for id, secret := range k.UpstreamCredentials {
			ids = append(ids, id)
			creds[id] = secret
		}
		sort.Strings(ids)
		out.UpstreamCredentialIDs = ids
		out.UpstreamCredentials = creds
	}
	return out
}

// Create issues a new API key with basic metadata. The plaintext key is returned only once.
func (s *APIKeyStore) Create(name, note string, expiresAt int64, createdBy string) (APIKeyRecord, string, error) {
	return s.CreateWithOptions(APIKeyCreateOptions{Name: name, Note: note, ExpiresAt: expiresAt, CreatedBy: createdBy})
}

// CreateWithOptions issues a new API key with optional model allowlist, quota overrides and tenant credentials.
func (s *APIKeyStore) CreateWithOptions(opts APIKeyCreateOptions) (APIKeyRecord, string, error) {
	name := strings.TrimSpace(opts.Name)
	note := strings.TrimSpace(opts.Note)
	if name == "" {
		return APIKeyRecord{}, "", errors.New("请输入 API Key 名称")
	}
	if len([]rune(name)) > 100 {
		return APIKeyRecord{}, "", errors.New("API Key 名称不能超过 100 个字符")
	}
	if len([]rune(note)) > 500 {
		return APIKeyRecord{}, "", errors.New("备注不能超过 500 个字符")
	}
	now := time.Now().UnixMilli()
	if opts.ExpiresAt != 0 && opts.ExpiresAt <= now {
		return APIKeyRecord{}, "", errors.New("过期时间必须晚于当前时间")
	}
	models, offPeakModels, err := normalizeKeyModelLists(opts.Models, opts.OffPeakModels)
	if err != nil {
		return APIKeyRecord{}, "", err
	}
	rl, err := normalizeAPIKeyRateLimit(opts.RateLimit)
	if err != nil {
		return APIKeyRecord{}, "", err
	}
	creds, err := normalizeKeyUpstreamCreds(opts.UpstreamCredentials)
	if err != nil {
		return APIKeyRecord{}, "", err
	}
	team := strings.TrimSpace(opts.Team)
	if len([]rune(team)) > 100 || strings.ContainsAny(team, "\r\n\t") {
		return APIKeyRecord{}, "", errors.New("团队/项目名称无效（最长 100 字符且不能包含换行/制表符）")
	}
	org := strings.TrimSpace(opts.Org)
	if len([]rune(org)) > 100 || strings.ContainsAny(org, "\r\n\t") {
		return APIKeyRecord{}, "", errors.New("组织名称无效（最长 100 字符且不能包含换行/制表符）")
	}
	secret := apiKeySecretPrefix + apiKeyRandomHex(24)
	dayKey, monthKey := apiKeyPeriodKeys(now)
	rec := apiKeyStored{
		ID: "key_" + apiKeyRandomHex(6), Name: name, Prefix: secret[:apiKeyPrefixLen], Last4: secret[len(secret)-4:],
		Note: note, Team: team, Org: org, Hash: apiKeyHash(secret), CreatedAt: now, CreatedBy: opts.CreatedBy, ExpiresAt: opts.ExpiresAt,
		DayKey: dayKey, MonthKey: monthKey,
		Models: models, OffPeakModels: offPeakModels, RateLimit: rl, UpstreamCredentials: creds,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, rec)
	s.rebuildIndexLocked()
	if err := s.saveLocked(); err != nil {
		s.keys = s.keys[:len(s.keys)-1]
		s.rebuildIndexLocked()
		return APIKeyRecord{}, "", fmt.Errorf("保存 API Key 失败：%v", err)
	}
	return rec.view(now), secret, nil
}

func (s *APIKeyStore) rollAllPeriodsLocked(now int64) {
	changed := false
	for i := range s.keys {
		if rollKeyPeriods(&s.keys[i], now) {
			changed = true
		}
	}
	if changed {
		s.markDirtyLocked()
	}
}

// OrgPeriodCost returns today's and this month's total spend for keys belonging to an organization.
func (s *APIKeyStore) OrgPeriodCost(org string, now int64) (daily, monthly float64) {
	if s == nil || org == "" {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollAllPeriodsLocked(now)
	day, month := apiKeyPeriodKeys(now)
	for i := range s.keys {
		k := &s.keys[i]
		if k.Org != org {
			continue
		}
		if k.DayKey == day {
			daily += k.DailyCostUsd
		}
		if k.MonthKey == month {
			monthly += k.MonthlyCostUsd
		}
	}
	return daily, monthly
}

// TeamPeriodCost returns current-day and current-month cost (USD) summed across API keys of a team.
func (s *APIKeyStore) TeamPeriodCost(team string, now int64) (daily, monthly float64) {
	if s == nil || team == "" {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollAllPeriodsLocked(now)
	for i := range s.keys {
		k := &s.keys[i]
		if k.Team != team {
			continue
		}
		daily += k.DailyCostUsd
		monthly += k.MonthlyCostUsd
	}
	return daily, monthly
}

// List returns API key metadata sorted newest first.
// Get returns a single key view by ID.
func (s *APIKeyStore) Get(id string) (APIKeyRecord, bool) {
	if s == nil {
		return APIKeyRecord{}, false
	}
	s.mu.Lock()
	now := time.Now().UnixMilli()
	for i := range s.keys {
		if s.keys[i].ID == id {
			rec := s.keys[i].view(now)
			s.mu.Unlock()
			out := []APIKeyRecord{rec}
			s.applySharedStats(out)
			return out[0], true
		}
	}
	s.mu.Unlock()
	return APIKeyRecord{}, false
}

func (s *APIKeyStore) List() []APIKeyRecord {
	s.mu.Lock()
	now := time.Now().UnixMilli()
	s.rollAllPeriodsLocked(now)
	out := make([]APIKeyRecord, 0, len(s.keys))
	for i := len(s.keys) - 1; i >= 0; i-- {
		out = append(out, s.keys[i].view(now))
	}
	s.mu.Unlock()
	s.applySharedStats(out)
	return out
}

// Update edits editable metadata (name/note/team/expiry and model access lists)
// of an existing key. Usage stats, secret hash, quotas and upstream credentials
// are preserved.
func (s *APIKeyStore) Update(id string, opts APIKeyUpdateOptions) (APIKeyRecord, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return APIKeyRecord{}, false, errors.New("缺少 API Key ID")
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return APIKeyRecord{}, false, errors.New("请输入 API Key 名称")
	}
	if len([]rune(name)) > 100 {
		return APIKeyRecord{}, false, errors.New("API Key 名称不能超过 100 个字符")
	}
	note := strings.TrimSpace(opts.Note)
	if len([]rune(note)) > 500 {
		return APIKeyRecord{}, false, errors.New("备注不能超过 500 个字符")
	}
	team := strings.TrimSpace(opts.Team)
	if len([]rune(team)) > 100 || strings.ContainsAny(team, "\r\n\t") {
		return APIKeyRecord{}, false, errors.New("团队/项目名称无效（最长 100 字符且不能包含换行/制表符）")
	}
	models, offPeakModels, err := normalizeKeyModelLists(opts.Models, opts.OffPeakModels)
	if err != nil {
		return APIKeyRecord{}, false, err
	}
	now := time.Now().UnixMilli()
	if opts.ExpiresAt != 0 && opts.ExpiresAt <= now {
		return APIKeyRecord{}, false, errors.New("过期时间必须晚于当前时间")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.keys {
		if s.keys[i].ID != id {
			continue
		}
		old := s.keys[i]
		s.keys[i].Name = name
		s.keys[i].Note = note
		s.keys[i].Team = team
		s.keys[i].ExpiresAt = opts.ExpiresAt
		s.keys[i].Models = models
		s.keys[i].OffPeakModels = offPeakModels
		if err := s.saveLocked(); err != nil {
			s.keys[i] = old
			return APIKeyRecord{}, false, fmt.Errorf("保存 API Key 失败：%v", err)
		}
		return s.keys[i].view(now), true, nil
	}
	return APIKeyRecord{}, false, nil
}

// Revoke disables a key immediately; the record is kept for audit.
func (s *APIKeyStore) Revoke(id string) (APIKeyRecord, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return APIKeyRecord{}, false, errors.New("缺少 API Key ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.keys {
		if s.keys[i].ID != id {
			continue
		}
		if s.keys[i].RevokedAt == 0 {
			s.keys[i].RevokedAt = time.Now().UnixMilli()
			if err := s.saveLocked(); err != nil {
				s.keys[i].RevokedAt = 0
				return APIKeyRecord{}, false, fmt.Errorf("保存 API Key 失败：%v", err)
			}
		}
		return s.keys[i].view(time.Now().UnixMilli()), true, nil
	}
	return APIKeyRecord{}, false, nil
}

// Rotate replaces the secret of an active key (old secret becomes invalid immediately)
// while preserving metadata, model allowlist, quota overrides and usage statistics.
func (s *APIKeyStore) Rotate(id string) (APIKeyRecord, string, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return APIKeyRecord{}, "", false, errors.New("缺少 API Key ID")
	}
	now := time.Now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.keys {
		if s.keys[i].ID != id {
			continue
		}
		k := &s.keys[i]
		if k.RevokedAt != 0 || (k.ExpiresAt != 0 && k.ExpiresAt <= now) {
			return k.view(now), "", true, errors.New("API Key 已撤销或已过期，无法轮换")
		}
		oldHash, oldPrefix, oldLast4 := k.Hash, k.Prefix, k.Last4
		secret := apiKeySecretPrefix + apiKeyRandomHex(24)
		k.Hash = apiKeyHash(secret)
		k.Prefix = secret[:apiKeyPrefixLen]
		k.Last4 = secret[len(secret)-4:]
		k.LastRotatedAt = now
		s.rebuildIndexLocked()
		if err := s.saveLocked(); err != nil {
			k.Hash, k.Prefix, k.Last4 = oldHash, oldPrefix, oldLast4
			s.rebuildIndexLocked()
			return APIKeyRecord{}, "", true, fmt.Errorf("保存 API Key 失败：%v", err)
		}
		return k.view(now), secret, true, nil
	}
	return APIKeyRecord{}, "", false, nil
}

// Validate checks a presented API key and updates its LastUsedAt (persisted via debounce).
func (s *APIKeyStore) Validate(token string) (APIKeyRecord, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return APIKeyRecord{}, false
	}
	h := apiKeyHash(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ok := s.byHash[h]
	if !ok {
		return APIKeyRecord{}, false
	}
	k := &s.keys[idx]
	now := time.Now().UnixMilli()
	if rollKeyPeriods(k, now) {
		s.markDirtyLocked()
	}
	if k.RevokedAt != 0 || (k.ExpiresAt != 0 && k.ExpiresAt <= now) {
		return k.view(now), false
	}
	k.LastUsedAt = now
	s.markDirtyLocked()
	return k.view(now), true
}

// RecordUsage accumulates per-key usage statistics (requests, total tokens, errors).
func (s *APIKeyStore) RecordUsage(id string, tokens int, ok bool) {
	s.RecordUsageDetail(id, tokens, 0, 0, ok)
}

// RecordUsageDetail accumulates per-key usage including prompt/completion split and estimated cost (USD).
func (s *APIKeyStore) RecordUsageDetail(id string, promptTokens, completionTokens int, costUSD float64, ok bool) {
	if s == nil || strings.TrimSpace(id) == "" {
		return
	}
	if promptTokens < 0 {
		promptTokens = 0
	}
	if completionTokens < 0 {
		completionTokens = 0
	}
	if costUSD < 0 || math.IsNaN(costUSD) || math.IsInf(costUSD, 0) {
		costUSD = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.keys {
		if s.keys[i].ID != id {
			continue
		}
		k := &s.keys[i]
		rollKeyPeriods(k, time.Now().UnixMilli())
		k.Requests++
		k.PromptTokens += int64(promptTokens)
		k.CompletionTokens += int64(completionTokens)
		k.Tokens += int64(promptTokens + completionTokens)
		k.CostUsd += costUSD
		k.DailyCostUsd += costUSD
		k.MonthlyCostUsd += costUSD
		if !ok {
			k.Errors++
		}
		k.LastUsedAt = time.Now().UnixMilli()
		s.recordSharedUsageLocked(id, promptTokens, completionTokens, costUSD, ok, k.LastUsedAt)
		s.markDirtyLocked()
		return
	}
}

// recordSharedUsageLocked atomically accumulates usage stats in Redis so every replica sees the same totals.
func (s *APIKeyStore) recordSharedUsageLocked(id string, promptTokens, completionTokens int, costUSD float64, ok bool, now int64) {
	if s.dist == nil || s.dist.Redis() == nil {
		return
	}
	rc := s.dist.Redis()
	key := s.dist.Key("keystats", id)
	failed := false
	note := func(err error) {
		if err != nil && !failed {
			failed = true
			s.dist.recordError()
		}
	}
	_, err := rc.HIncrBy(key, "requests", 1)
	note(err)
	if promptTokens > 0 {
		_, err = rc.HIncrBy(key, "promptTokens", int64(promptTokens))
		note(err)
	}
	if completionTokens > 0 {
		_, err = rc.HIncrBy(key, "completionTokens", int64(completionTokens))
		note(err)
	}
	if costUSD > 0 {
		_, err = rc.HIncrByFloat(key, "costUsd", costUSD)
		note(err)
		day, month := apiKeyPeriodKeys(now)
		_, err = rc.HIncrByFloat(key, "dcost:"+day, costUSD)
		note(err)
		_, err = rc.HIncrByFloat(key, "mcost:"+month, costUSD)
		note(err)
	}
	if !ok {
		_, err = rc.HIncrBy(key, "errors", 1)
		note(err)
	}
	note(rc.HSet(key, "lastUsedAt", strconv.FormatInt(now, 10)))
}

// applySharedStats overlays Redis-shared usage stats onto API key views when distributed storage is enabled.
func (s *APIKeyStore) applySharedStats(recs []APIKeyRecord) {
	if s == nil || len(recs) == 0 {
		return
	}
	s.mu.Lock()
	ds := s.dist
	s.mu.Unlock()
	if ds == nil || ds.Redis() == nil {
		return
	}
	rc := ds.Redis()
	now := time.Now().UnixMilli()
	day, month := apiKeyPeriodKeys(now)
	for i := range recs {
		rec := &recs[i]
		if rec.ID == "" {
			continue
		}
		m, err := rc.HGetAll(ds.Key("keystats", rec.ID))
		if err != nil {
			ds.recordError()
			return
		}
		if len(m) == 0 {
			continue
		}
		parseI := func(name string) int64 {
			v, _ := strconv.ParseInt(string(m[name]), 10, 64)
			return v
		}
		parseF := func(name string) float64 {
			v, _ := strconv.ParseFloat(string(m[name]), 64)
			return v
		}
		rec.Requests = parseI("requests")
		rec.PromptTokens = parseI("promptTokens")
		rec.CompletionTokens = parseI("completionTokens")
		rec.Tokens = rec.PromptTokens + rec.CompletionTokens
		rec.CostUsd = parseF("costUsd")
		rec.DailyCostUsd = parseF("dcost:" + day)
		rec.MonthlyCostUsd = parseF("mcost:" + month)
		rec.Errors = parseI("errors")
		if v := parseI("lastUsedAt"); v > rec.LastUsedAt {
			rec.LastUsedAt = v
		}
	}
}

// Stats returns (active, revoked, expired, total) key counts.
func (s *APIKeyStore) Stats() (int, int, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UnixMilli()
	s.rollAllPeriodsLocked(now)
	active, revoked, expired := 0, 0, 0
	for i := range s.keys {
		k := &s.keys[i]
		if k.RevokedAt != 0 {
			revoked++
		} else if k.ExpiresAt != 0 && k.ExpiresAt <= now {
			expired++
		} else {
			active++
		}
	}
	return active, revoked, expired, len(s.keys)
}

// ExpiringSoon returns active keys expiring within the given duration, soonest first.
func (s *APIKeyStore) ExpiringSoon(within time.Duration) []APIKeyRecord {
	s.mu.Lock()
	now := time.Now().UnixMilli()
	limit := now + within.Milliseconds()
	out := make([]APIKeyRecord, 0)
	for i := range s.keys {
		k := &s.keys[i]
		if k.RevokedAt != 0 || k.ExpiresAt == 0 || k.ExpiresAt <= now || k.ExpiresAt > limit {
			continue
		}
		out = append(out, k.view(now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExpiresAt < out[j].ExpiresAt })
	s.mu.Unlock()
	s.applySharedStats(out)
	return out
}

// CountActive returns active/total counts.
func (s *APIKeyStore) CountActive() (int, int) {
	active, _, _, total := s.Stats()
	return active, total
}

// extractAPIKey finds a gateway API key from Authorization: Bearer, x-api-key or api-key.
func extractAPIKey(headers http.Header) string {
	if headers == nil {
		return ""
	}
	auth := strings.TrimSpace(headers.Get("Authorization"))
	if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if v := strings.TrimSpace(headers.Get("x-api-key")); v != "" {
		return v
	}
	if v := strings.TrimSpace(headers.Get("api-key")); v != "" {
		return v
	}
	return ""
}

// Rekey rewrites api-keys.json with the currently active encryption codec (used by --rekey after key rotation).
func (s *APIKeyStore) Rekey() (int, error) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return len(s.keys), nil
	}
	if _, err := os.Stat(s.path); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	if err := s.saveLocked(); err != nil {
		return 0, err
	}
	return len(s.keys), nil
}

// ExportStored returns all stored records (including hashes) for cluster replication.
func (s *APIKeyStore) ExportStored() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.MarshalIndent(apiKeysFileFormat{Version: 1, Keys: s.keys}, "", "  ")
}

// ReplaceFromJSON replaces the store from replicated state and persists it.
func (s *APIKeyStore) ReplaceFromJSON(data []byte) error {
	var f apiKeysFileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = f.Keys
	s.rebuildIndexLocked()
	return s.saveLocked()
}

// SortedIDs is a helper for deterministic tests.
func (s *APIKeyStore) SortedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.keys))
	for _, k := range s.keys {
		ids = append(ids, k.ID)
	}
	sort.Strings(ids)
	return ids
}
