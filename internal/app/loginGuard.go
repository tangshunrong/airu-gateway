package app

import (
	"sync"
	"time"
)

type loginAttempt struct {
	failures int
	firstAt  int64
	lockedAt int64
}

// LoginGuard throttles password login brute-force attempts per client IP and per IP+username.
type LoginGuard struct {
	mu       sync.Mutex
	ip       map[string]*loginAttempt
	accounts map[string]*loginAttempt
	now      func() time.Time
}

func NewLoginGuard() *LoginGuard {
	return &LoginGuard{ip: map[string]*loginAttempt{}, accounts: map[string]*loginAttempt{}, now: time.Now}
}

const (
	loginWindowMs      = int64(10 * 60 * 1000)
	loginLockMs        = int64(5 * 60 * 1000)
	loginMaxPerAccount = 5
	loginMaxPerIP      = 20
)

func (g *LoginGuard) stateFor(m map[string]*loginAttempt, key string, now int64) (*loginAttempt, bool) {
	st := m[key]
	if st == nil {
		st = &loginAttempt{firstAt: now}
		m[key] = st
	}
	// reset window if expired and not locked
	if st.lockedAt > 0 && now-st.lockedAt >= loginLockMs {
		delete(m, key)
		st = &loginAttempt{firstAt: now}
		m[key] = st
	} else if st.lockedAt == 0 && now-st.firstAt >= loginWindowMs {
		st = &loginAttempt{firstAt: now}
		m[key] = st
	}
	return st, st.lockedAt > 0
}

// Blocked reports whether a login attempt should be rejected, and retry-after seconds when blocked.
func (g *LoginGuard) Blocked(ip, username string) (int, bool) {
	if g == nil {
		return 0, false
	}
	now := g.now().UnixMilli()
	g.mu.Lock()
	defer g.mu.Unlock()
	keys := []struct {
		m   map[string]*loginAttempt
		key string
		max int
	}{
		{g.ip, "ip:" + ip, loginMaxPerIP},
		{g.accounts, "acc:" + ip + "|" + username, loginMaxPerAccount},
	}
	for _, k := range keys {
		st, locked := g.stateFor(k.m, k.key, now)
		if locked {
			remain := loginLockMs - (now - st.lockedAt)
			if remain < 1000 {
				remain = 1000
			}
			return int((remain + 999) / 1000), true
		}
		if st.failures >= k.max {
			st.lockedAt = now
			return int((loginLockMs + 999) / 1000), true
		}
	}
	return 0, false
}

// Fail records a failed login attempt.
func (g *LoginGuard) Fail(ip, username string) {
	if g == nil {
		return
	}
	now := g.now().UnixMilli()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range []struct {
		m   map[string]*loginAttempt
		key string
		max int
	}{
		{g.ip, "ip:" + ip, loginMaxPerIP},
		{g.accounts, "acc:" + ip + "|" + username, loginMaxPerAccount},
	} {
		st, _ := g.stateFor(k.m, k.key, now)
		st.failures++
		if st.failures >= k.max {
			st.lockedAt = now
		}
	}
}

// Success clears failures for the account key (IP-wide counter is left to expire naturally).
func (g *LoginGuard) Success(ip, username string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	delete(g.accounts, "acc:"+ip+"|"+username)
	g.mu.Unlock()
}
