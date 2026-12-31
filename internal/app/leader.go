package app

import (
	"fmt"
	"sync"
	"time"
)

// LeaderElector implements a Redis-backed lease lock so only one replica performs leader-only
// background coordination tasks (cluster replication reconcile, shared-state maintenance).
type LeaderElector struct {
	store  *DistributedStore
	name   string
	nodeID string
	ttlMs  int64

	mu          sync.RWMutex
	token       string
	leader      bool
	holder      string
	term        uint64
	lastRenewAt int64
	lastErr     string
	started     bool
	stopCh      chan struct{}
	doneCh      chan struct{}
}

func NewLeaderElector(store *DistributedStore, name, nodeID string, ttlSec int) *LeaderElector {
	if ttlSec < 5 {
		ttlSec = 15
	}
	if name == "" {
		name = "cluster"
	}
	return &LeaderElector{store: store, name: name, nodeID: nodeID, ttlMs: int64(ttlSec) * 1000}
}

func (l *LeaderElector) key() string     { return "leader:" + l.name }
func (l *LeaderElector) lockKey() string { return "lock:" + l.key() }

// Start begins acquiring/renewing the lease in the background.
func (l *LeaderElector) Start() {
	if l == nil || l.store == nil || l.store.Redis() == nil {
		return
	}
	l.mu.Lock()
	if l.started {
		l.mu.Unlock()
		return
	}
	l.started = true
	l.stopCh = make(chan struct{})
	l.doneCh = make(chan struct{})
	stop, done := l.stopCh, l.doneCh
	l.mu.Unlock()
	go func() {
		defer close(done)
		l.tick()
		interval := time.Duration(l.ttlMs/3) * time.Millisecond
		if interval < time.Second {
			interval = time.Second
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				l.tick()
			case <-stop:
				l.Release()
				return
			}
		}
	}()
}

func (l *LeaderElector) Stop() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if !l.started {
		l.mu.Unlock()
		return
	}
	l.started = false
	stop, done := l.stopCh, l.doneCh
	l.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (l *LeaderElector) tick() {
	if l == nil || l.store == nil || l.store.Redis() == nil {
		return
	}
	l.mu.RLock()
	token := l.token
	isLeader := l.leader
	l.mu.RUnlock()
	now := time.Now().UnixMilli()
	if isLeader && token != "" {
		if l.store.RenewLock(l.key(), token, l.ttlMs) {
			l.mu.Lock()
			l.lastRenewAt = now
			l.lastErr = ""
			l.mu.Unlock()
			return
		}
		// Lost the lease (expired or another node acquired it).
		l.mu.Lock()
		l.leader = false
		l.token = ""
		l.lastErr = "lease lost"
		l.mu.Unlock()
	}
	newToken := fmt.Sprintf("%s|%d|%s", l.nodeID, now, randomHexBytesLocal(6))
	ok, err := l.store.AcquireLock(l.key(), newToken, l.ttlMs)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.leader = false
		l.lastErr = err.Error()
		return
	}
	if ok {
		l.leader = true
		l.token = newToken
		l.holder = l.nodeID
		l.term++
		l.lastRenewAt = now
		l.lastErr = ""
		return
	}
	l.leader = false
	l.token = ""
	if cur, found, gerr := l.store.GetBytes(l.lockKey()); gerr == nil && found {
		raw := string(cur)
		l.holder = raw
		if i := indexByte(raw, '|'); i > 0 {
			l.holder = raw[:i]
		}
	}
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// Release best-effort releases the lease if held.
func (l *LeaderElector) Release() {
	if l == nil || l.store == nil || l.store.Redis() == nil {
		return
	}
	l.mu.Lock()
	token := l.token
	wasLeader := l.leader
	l.leader = false
	l.token = ""
	l.mu.Unlock()
	if wasLeader && token != "" {
		l.store.ReleaseLock(l.key(), token)
	}
}

func (l *LeaderElector) IsLeader() bool {
	if l == nil {
		return false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.leader
}

// Status returns leader election state for snapshots/metrics.
func (l *LeaderElector) Status() map[string]any {
	if l == nil {
		return map[string]any{"enabled": false}
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return map[string]any{
		"enabled": true, "leader": l.leader, "nodeId": l.nodeID, "term": l.term,
		"ttlMs": l.ttlMs, "lastRenewAt": l.lastRenewAt, "lastError": l.lastErr,
	}
}
