package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

const clusterMetaFile = "cluster-meta.json"

type clusterMeta struct {
	UpdatedAt int64 `json:"updatedAt"`
}

type clusterSnapshot struct {
	NodeID    string          `json:"nodeId"`
	UpdatedAt int64           `json:"updatedAt"`
	Config    json.RawMessage `json:"config"`
	APIKeys   json.RawMessage `json:"apiKeys,omitempty"`
	AuthState json.RawMessage `json:"authState,omitempty"`
}

type clusterRevocation struct {
	NodeID    string `json:"nodeId"`
	JTI       string `json:"jti"`
	ExpiresAt int64  `json:"expiresAt"`
}

// ClusterManager replicates control-plane state (config, API keys, auth-state) across gateway replicas
// using HMAC-authenticated peer-to-peer HTTP calls. Inference traffic remains fully active-active;
// dynamic pool / rate limit counters are per replica (see docs/HA.md).
type ClusterManager struct {
	gw           *Gateway
	mu           sync.Mutex
	enabled      bool
	secret       []byte
	nodeID       string
	peers        []string
	syncInterval time.Duration
	lastUpdated  int64
	stopCh       chan struct{}
	stopOnce     sync.Once
	wg           sync.WaitGroup
	started      bool
	applying     atomic.Bool
	client       *http.Client
	leader       *LeaderElector
}

func newClusterManager(g *Gateway) *ClusterManager {
	return &ClusterManager{gw: g, stopCh: make(chan struct{}), client: &http.Client{Timeout: 5 * time.Second}}
}

func (c *ClusterManager) Configure(cfg *config.Config) {
	if c == nil || cfg == nil {
		return
	}
	secret := strings.TrimSpace(c.gw.ClusterSecret)
	if secret == "" {
		secret = strings.TrimSpace(os.Getenv("AIRU_CLUSTER_SECRET"))
	}
	nodeID := strings.TrimSpace(cfg.Cluster.NodeID)
	if nodeID == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "airu"
		}
		nodeID = host
		if c.gw.Port > 0 {
			nodeID = fmt.Sprintf("%s-%d", host, c.gw.Port)
		}
	}
	c.mu.Lock()
	c.secret = []byte(secret)
	c.nodeID = nodeID
	c.peers = append([]string(nil), cfg.Cluster.Peers...)
	iv := time.Duration(cfg.Cluster.SyncIntervalMs) * time.Millisecond
	if iv < time.Second {
		iv = 5 * time.Second
	}
	c.syncInterval = iv
	c.enabled = cfg.Cluster.Enabled && secret != ""
	c.loadMetaLocked()
	if c.leader != nil {
		c.leader.Stop()
		c.leader = nil
	}
	if c.enabled && cfg.Cluster.LeaderElection && c.gw.Distributed() != nil && c.gw.Distributed().Redis() != nil {
		c.leader = NewLeaderElector(c.gw.Distributed(), "cluster", nodeID, int(cfg.Cluster.LeaderTtlSec))
	}
	c.mu.Unlock()
	if cfg.Cluster.Enabled && secret == "" {
		c.gw.Logger.Warn("[集群] cluster.enabled=true 但未设置 AIRU_CLUSTER_SECRET，集群同步已禁用（请设置共享密钥后重启）")
	}
}

// LeaderStatus exposes leader election state for snapshots and metrics.
func (c *ClusterManager) LeaderStatus() map[string]any {
	if c == nil {
		return map[string]any{"enabled": false}
	}
	c.mu.Lock()
	l := c.leader
	c.mu.Unlock()
	if l == nil {
		return map[string]any{"enabled": false}
	}
	return l.Status()
}

func (c *ClusterManager) Enabled() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled
}

func (c *ClusterManager) metaPath() string {
	if c == nil || c.gw == nil || strings.TrimSpace(c.gw.DataDir) == "" {
		return ""
	}
	return filepath.Join(c.gw.DataDir, clusterMetaFile)
}

func (c *ClusterManager) loadMetaLocked() {
	p := c.metaPath()
	if p == "" {
		return
	}
	if b, err := os.ReadFile(p); err == nil {
		var m clusterMeta
		if json.Unmarshal(b, &m) == nil && m.UpdatedAt > c.lastUpdated {
			c.lastUpdated = m.UpdatedAt
		}
	}
}

func (c *ClusterManager) saveMetaLocked() {
	p := c.metaPath()
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o750)
	b, _ := json.MarshalIndent(clusterMeta{UpdatedAt: c.lastUpdated}, "", "  ")
	tmp := p + ".tmp"
	if os.WriteFile(tmp, append(b, '\n'), 0o600) == nil {
		_ = os.Chmod(tmp, 0o600)
		_ = os.Rename(tmp, p)
	}
}

func (c *ClusterManager) Start() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if !c.enabled || c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	iv := c.syncInterval
	c.wg.Add(1)
	c.mu.Unlock()
	c.gw.Logger.Info(fmt.Sprintf("[集群] 控制面同步已启用（实验性）：nodeId=%s、peers=%d、interval=%s", c.nodeId(), len(c.peerList()), iv))
	c.mu.Lock()
	leader := c.leader
	c.mu.Unlock()
	if leader != nil {
		leader.Start()
	}
	go func() {
		defer c.wg.Done()
		c.syncTick()
		ticker := time.NewTicker(iv)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.syncTick()
			case <-c.stopCh:
				return
			}
		}
	}()
}

func (c *ClusterManager) Stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() { close(c.stopCh) })
	c.wg.Wait()
	c.mu.Lock()
	leader := c.leader
	c.mu.Unlock()
	if leader != nil {
		leader.Stop()
	}
}

// syncTick reconciles control-plane state: shared Redis snapshot first, then peer HTTP sync (leader) or shared poll.
func (c *ClusterManager) syncTick() {
	if c == nil || !c.Enabled() {
		return
	}
	c.applySharedSnapshot()
	c.mu.Lock()
	leader := c.leader
	c.mu.Unlock()
	if leader == nil {
		c.syncFromPeers()
		return
	}
	if leader.IsLeader() {
		c.syncFromPeers()
		c.publishSharedSnapshot()
	}
}

func (c *ClusterManager) storeSharedSnapshot(snap *clusterSnapshot) {
	if c == nil || snap == nil || c.gw == nil {
		return
	}
	ds := c.gw.Distributed()
	if ds == nil || ds.Redis() == nil {
		return
	}
	body, err := json.Marshal(snap)
	if err != nil {
		return
	}
	token := randomHexBytesLocal(8)
	locked := false
	for i := 0; i < 10; i++ {
		ok, lerr := ds.AcquireLock("cluster:snapshot", token, 2000)
		if lerr != nil {
			return
		}
		if ok {
			locked = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !locked {
		return
	}
	defer ds.ReleaseLock("cluster:snapshot", token)
	if cur, ok, gerr := ds.GetBytes("cluster:snapshot"); gerr == nil && ok {
		var existing clusterSnapshot
		if json.Unmarshal(cur, &existing) == nil && existing.UpdatedAt >= snap.UpdatedAt {
			return
		}
	}
	_ = ds.SetBytes("cluster:snapshot", body, 0)
}

func (c *ClusterManager) publishSharedSnapshot() {
	ts := c.currentUpdated()
	if ts <= 0 {
		return
	}
	snap, err := c.buildSnapshot(ts)
	if err == nil {
		c.storeSharedSnapshot(snap)
	}
}

func (c *ClusterManager) applySharedSnapshot() {
	if c == nil || c.gw == nil {
		return
	}
	ds := c.gw.Distributed()
	if ds == nil || ds.Redis() == nil {
		return
	}
	raw, ok, err := ds.GetBytes("cluster:snapshot")
	if err != nil || !ok || len(raw) == 0 {
		return
	}
	var snap clusterSnapshot
	if json.Unmarshal(raw, &snap) != nil || snap.NodeID == "" || len(snap.Config) == 0 {
		return
	}
	if snap.NodeID == c.nodeId() || snap.UpdatedAt <= c.currentUpdated() {
		return
	}
	if err := c.applySnapshot(&snap); err != nil {
		c.gw.Logger.Warn(fmt.Sprintf("[集群] 应用共享存储快照失败：%v", err))
		return
	}
	c.gw.Logger.Info(fmt.Sprintf("[集群] 已从 Redis 共享存储同步控制面状态（updatedAt=%d）", snap.UpdatedAt))
}

func (c *ClusterManager) nodeId() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nodeID
}

func (c *ClusterManager) peerList() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.peers...)
}

func (c *ClusterManager) signHeaders(method, path string, body []byte) map[string]string {
	c.mu.Lock()
	secret := append([]byte(nil), c.secret...)
	nodeID := c.nodeID
	c.mu.Unlock()
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	bodySum := sha256.Sum256(body)
	msg := ts + "\n" + method + "\n" + path + "\n" + hex.EncodeToString(bodySum[:])
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(msg))
	return map[string]string{
		"X-Airu-Node":      nodeID,
		"X-Airu-Timestamp": ts,
		"X-Airu-Signature": hex.EncodeToString(mac.Sum(nil)),
	}
}

func (c *ClusterManager) verifyRequest(r *http.Request, body []byte) bool {
	c.mu.Lock()
	secret := append([]byte(nil), c.secret...)
	enabled := c.enabled
	c.mu.Unlock()
	if !enabled || len(secret) == 0 {
		return false
	}
	tsRaw := strings.TrimSpace(r.Header.Get("X-Airu-Timestamp"))
	sig := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Airu-Signature")))
	ts, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil || sig == "" {
		return false
	}
	now := time.Now().UnixMilli()
	if ts < now-5*60*1000 || ts > now+5*60*1000 {
		return false
	}
	bodySum := sha256.Sum256(body)
	msg := tsRaw + "\n" + r.Method + "\n" + r.URL.Path + "\n" + hex.EncodeToString(bodySum[:])
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(msg))
	return hmac.Equal([]byte(sig), []byte(hex.EncodeToString(mac.Sum(nil))))
}

func (c *ClusterManager) buildSnapshot(ts int64) (*clusterSnapshot, error) {
	g := c.gw
	cfg := g.Config()
	if cfg == nil {
		return nil, fmt.Errorf("配置未加载")
	}
	cfgRaw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	snap := &clusterSnapshot{
		NodeID: c.nodeId(), UpdatedAt: ts, Config: cfgRaw,
	}
	if g.APIKeys != nil {
		if b, err := g.APIKeys.ExportStored(); err == nil {
			snap.APIKeys = b
		}
	}
	if g.Auth != nil {
		if b := g.Auth.ExportStateJSON(); len(b) > 0 {
			snap.AuthState = b
		}
	}
	return snap, nil
}

// BroadcastState pushes the current control-plane snapshot to all peers (last-write-wins by updatedAt).
func (c *ClusterManager) BroadcastState() {
	if c == nil || !c.Enabled() {
		return
	}
	c.mu.Lock()
	ts := time.Now().UnixMilli()
	if ts <= c.lastUpdated {
		ts = c.lastUpdated + 1
	}
	c.lastUpdated = ts
	c.saveMetaLocked()
	peers := append([]string(nil), c.peers...)
	c.mu.Unlock()
	snap, err := c.buildSnapshot(ts)
	if err != nil {
		return
	}
	c.storeSharedSnapshot(snap)
	body, _ := json.Marshal(snap)
	path := "/internal/cluster/apply"
	headers := c.signHeaders(http.MethodPost, path, body)
	for _, peer := range peers {
		go func(peer string) {
			req, err := http.NewRequest(http.MethodPost, strings.TrimRight(peer, "/")+path, bytes.NewReader(body))
			if err != nil {
				return
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := c.client.Do(req)
			if err != nil {
				c.gw.Logger.Warn(fmt.Sprintf("[集群] 推送状态到 peer %s 失败：%v", peer, err))
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
			if resp.StatusCode >= 300 {
				c.gw.Logger.Warn(fmt.Sprintf("[集群] peer %s 返回 %d", peer, resp.StatusCode))
			}
		}(peer)
	}
}

func (c *ClusterManager) syncFromPeers() {
	if c == nil || !c.Enabled() {
		return
	}
	path := "/internal/cluster/snapshot"
	headers := c.signHeaders(http.MethodGet, path, nil)
	for _, peer := range c.peerList() {
		req, err := http.NewRequest(http.MethodGet, strings.TrimRight(peer, "/")+path, nil)
		if err != nil {
			continue
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.client.Do(req)
		if err != nil {
			continue
		}
		limited := io.LimitReader(resp.Body, 16*1024*1024)
		body, err := io.ReadAll(limited)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			continue
		}
		var snap clusterSnapshot
		if json.Unmarshal(body, &snap) != nil || snap.NodeID == "" || snap.UpdatedAt <= 0 {
			continue
		}
		if snap.NodeID == c.nodeId() {
			continue
		}
		localUpdated := c.currentUpdated()
		if snap.UpdatedAt < localUpdated {
			// Local control plane is newer than the peer (e.g. an earlier push was lost):
			// push our snapshot back so the peer converges without waiting for another mutation.
			c.pushLocalSnapshot(peer)
			continue
		}
		if snap.UpdatedAt == localUpdated {
			continue
		}
		if err := c.applySnapshot(&snap); err != nil {
			c.gw.Logger.Warn(fmt.Sprintf("[集群] 应用 peer %s 快照失败：%v", peer, err))
			continue
		}
		c.gw.Logger.Info(fmt.Sprintf("[集群] 已从 peer %s 同步控制面状态（updatedAt=%d）", peer, snap.UpdatedAt))
	}
}

// pushLocalSnapshot sends the current local control-plane state to a single peer.
func (c *ClusterManager) pushLocalSnapshot(peer string) {
	ts := c.currentUpdated()
	if ts <= 0 {
		return
	}
	snap, err := c.buildSnapshot(ts)
	if err != nil {
		return
	}
	body, _ := json.Marshal(snap)
	path := "/internal/cluster/apply"
	headers := c.signHeaders(http.MethodPost, path, body)
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(peer, "/")+path, bytes.NewReader(body))
	if err != nil {
		return
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		c.gw.Logger.Warn(fmt.Sprintf("[集群] 向 peer %s 补推状态失败：%v", peer, err))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		c.gw.Logger.Warn(fmt.Sprintf("[集群] 向 peer %s 补推状态被拒绝：HTTP %d", peer, resp.StatusCode))
		return
	}
	c.gw.Logger.Info(fmt.Sprintf("[集群] 本地状态较新，已向 peer %s 补推控制面状态（updatedAt=%d）", peer, ts))
}

func (c *ClusterManager) currentUpdated() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastUpdated
}

func (c *ClusterManager) applySnapshot(snap *clusterSnapshot) error {
	if snap == nil || snap.NodeID == "" || len(snap.Config) == 0 {
		return fmt.Errorf("快照不完整")
	}
	c.mu.Lock()
	if snap.NodeID == c.nodeID || snap.UpdatedAt <= c.lastUpdated {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	if !c.applying.CompareAndSwap(false, true) {
		return fmt.Errorf("正在应用其它快照")
	}
	defer c.applying.Store(false)
	g := c.gw
	dec := json.NewDecoder(bytes.NewReader(snap.Config))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return fmt.Errorf("解析配置失败：%v", err)
	}
	cfg, err := g.UpdateConfig(raw)
	if err != nil {
		return err
	}
	if g.Auth != nil {
		g.Auth.ApplyConfigAuth(cfg.Auth)
		if len(snap.AuthState) > 0 {
			if err := g.Auth.ReplaceState(snap.AuthState); err != nil {
				return fmt.Errorf("应用 auth-state 失败：%v", err)
			}
		}
	}
	if len(snap.APIKeys) > 0 && g.APIKeys != nil {
		if err := g.APIKeys.ReplaceFromJSON(snap.APIKeys); err != nil {
			return fmt.Errorf("应用 API Keys 失败：%v", err)
		}
	}
	c.mu.Lock()
	if snap.UpdatedAt > c.lastUpdated {
		c.lastUpdated = snap.UpdatedAt
		c.saveMetaLocked()
	}
	c.mu.Unlock()
	return nil
}

// BroadcastRevocation propagates a signed-session logout revocation to peers.
func (c *ClusterManager) BroadcastRevocation(token string) {
	if c == nil || !c.Enabled() || c.gw.Auth == nil {
		return
	}
	jti, exp, ok := c.gw.Auth.RevokeSignedToken(token)
	if !ok {
		return
	}
	c.BroadcastRevocationJTI(jti, exp)
}

// BroadcastRevocationJTI propagates a signed-session revocation by JTI (used by session management).
func (c *ClusterManager) BroadcastRevocationJTI(jti string, exp int64) {
	if c == nil || !c.Enabled() || strings.TrimSpace(jti) == "" {
		return
	}
	payload, _ := json.Marshal(clusterRevocation{NodeID: c.nodeId(), JTI: jti, ExpiresAt: exp})
	path := "/internal/cluster/revoke"
	headers := c.signHeaders(http.MethodPost, path, payload)
	for _, peer := range c.peerList() {
		go func(peer string) {
			req, err := http.NewRequest(http.MethodPost, strings.TrimRight(peer, "/")+path, bytes.NewReader(payload))
			if err != nil {
				return
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			req.Header.Set("Content-Type", "application/json")
			if resp, err := c.client.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
			}
		}(peer)
	}
}

// handleClusterInternal serves authenticated cluster-internal endpoints.
func (g *Gateway) handleClusterInternal(w http.ResponseWriter, r *http.Request, pathname, method string) {
	c := g.Cluster
	if c == nil || !c.Enabled() {
		sendJSON(w, 404, map[string]any{"ok": false, "error": "Not Found"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		sendJSON(w, 400, map[string]any{"ok": false, "error": "读取请求体失败"})
		return
	}
	if !c.verifyRequest(r, body) {
		sendJSON(w, 401, map[string]any{"ok": false, "error": "集群签名校验失败"})
		return
	}
	switch {
	case pathname == "/internal/cluster/snapshot" && method == http.MethodGet:
		snap, err := c.buildSnapshot(c.currentUpdated())
		if err != nil {
			sendJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		sendJSON(w, 200, snap)
		return
	case pathname == "/internal/cluster/apply" && method == http.MethodPost:
		var snap clusterSnapshot
		if err := json.Unmarshal(body, &snap); err != nil {
			sendJSON(w, 400, map[string]any{"ok": false, "error": "快照 JSON 无效"})
			return
		}
		if err := c.applySnapshot(&snap); err != nil {
			sendJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "applied": true, "updatedAt": snap.UpdatedAt})
		return
	case pathname == "/internal/cluster/revoke" && method == http.MethodPost:
		var rev clusterRevocation
		if err := json.Unmarshal(body, &rev); err != nil || rev.JTI == "" {
			sendJSON(w, 400, map[string]any{"ok": false, "error": "撤销请求无效"})
			return
		}
		if g.Auth != nil {
			g.Auth.RevokeJTI(rev.JTI, rev.ExpiresAt)
		}
		sendJSON(w, 200, map[string]any{"ok": true})
		return
	default:
		sendJSON(w, 404, map[string]any{"ok": false, "error": "Not Found"})
	}
}

func (g *Gateway) broadcastClusterStateMaybe() {
	if g != nil && g.Cluster != nil {
		g.Cluster.BroadcastState()
	}
}

var _ = util.Version
