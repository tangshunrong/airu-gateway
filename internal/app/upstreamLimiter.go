package app

import (
	"fmt"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

type upstreamLimitState struct {
	windowStart int64
	requests    int64
	tokens      int64
	active      int64
}

type upstreamLease struct {
	id          string
	tokens      int64
	windowStart int64
}

// UpstreamLimiter enforces optional per-upstream RPM/TPM/concurrency limits.
type UpstreamLimiter struct {
	mu     sync.Mutex
	states map[string]*upstreamLimitState
}

func NewUpstreamLimiter() *UpstreamLimiter {
	return &UpstreamLimiter{states: map[string]*upstreamLimitState{}}
}

// Admit checks per-upstream limits; returns (lease, "", ok) or (nil, reason, false).
func (l *UpstreamLimiter) Admit(up *config.Upstream, promptTokens int64, now int64) (*upstreamLease, string, bool) {
	if l == nil || up == nil {
		return nil, "", true
	}
	if up.MaxRPM <= 0 && up.MaxTPM <= 0 && up.MaxConcurrency <= 0 {
		return nil, "", true
	}
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	if promptTokens < 0 {
		promptTokens = 0
	}
	ws := rateWindowStart(now, 60000)
	maxRPM := int64(up.MaxRPM)
	maxTPM := int64(up.MaxTPM)
	maxConc := int64(up.MaxConcurrency)
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.states[up.ID]
	if st == nil {
		st = &upstreamLimitState{windowStart: ws}
		l.states[up.ID] = st
	} else if st.windowStart != ws {
		st.windowStart = ws
		st.requests = 0
		st.tokens = 0
	}
	if maxConc > 0 && st.active >= maxConc {
		return nil, fmt.Sprintf("上游实例并发已达上限 %d", maxConc), false
	}
	if maxRPM > 0 && st.requests+1 > maxRPM {
		return nil, fmt.Sprintf("上游实例每分钟请求上限 %d 已用尽", maxRPM), false
	}
	if maxTPM > 0 && st.tokens+promptTokens > maxTPM {
		return nil, fmt.Sprintf("上游实例每分钟 Token 上限 %d 已用尽", maxTPM), false
	}
	st.requests++
	st.tokens += promptTokens
	st.active++
	if len(l.states) > 100000 {
		for id, s := range l.states {
			if s.active <= 0 && s.windowStart < ws {
				delete(l.states, id)
			}
		}
	}
	return &upstreamLease{id: up.ID, tokens: promptTokens, windowStart: ws}, "", true
}

// Release frees a per-upstream concurrency slot and adds output tokens to the current minute window.
func (l *UpstreamLimiter) Release(lease *upstreamLease, tokensOut int, now int64) {
	if l == nil || lease == nil {
		return
	}
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	ws := rateWindowStart(now, 60000)
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.states[lease.id]
	if st == nil {
		return
	}
	if st.active > 0 {
		st.active--
	}
	if tokensOut > 0 {
		if st.windowStart != ws {
			st.windowStart = ws
			st.requests = 0
			st.tokens = 0
		}
		st.tokens += int64(tokensOut)
	}
}
