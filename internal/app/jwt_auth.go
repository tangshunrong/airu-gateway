package app

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/jwtauth"
)

// ErrJWTNoModels indicates the token has no model permission after allowlist intersection.
var ErrJWTNoModels = errors.New("JWT 无权访问任何模型")

// JWTAuthRuntime validates stateless inference bearer tokens (OIDC/JWT) and maps claims to an APIKeyRecord.
type JWTAuthRuntime struct {
	cfg      config.JWTAuthConfig
	verifier *jwtauth.Verifier
	mu       sync.Mutex
	stopCh   chan struct{}
	doneCh   chan struct{}
	started  bool
}

// NewJWTAuthRuntime constructs the runtime verifier; returns nil when disabled.
func NewJWTAuthRuntime(cfg config.JWTAuthConfig) (*JWTAuthRuntime, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	client, err := jwtauth.HTTPClient(timeout, cfg.InsecureSkipVerify, cfg.TLSCAFile)
	if err != nil {
		return nil, err
	}
	v, err := jwtauth.NewVerifier(jwtauth.Options{
		Issuer: cfg.Issuer, Audience: cfg.Audience, JWKSURL: cfg.JWKSURL, HMACSecret: cfg.HMACSecret,
		Algorithms: cfg.Algorithms, HTTPClient: client,
	})
	if err != nil {
		return nil, err
	}
	return &JWTAuthRuntime{cfg: cfg, verifier: v}, nil
}

// Start launches background JWKS refresh so signing key rotations are picked up before traffic hits them.
func (j *JWTAuthRuntime) Start() {
	if j == nil || j.verifier == nil || !j.verifier.HasJWKS() {
		return
	}
	j.mu.Lock()
	if j.started {
		j.mu.Unlock()
		return
	}
	j.started = true
	j.stopCh = make(chan struct{})
	j.doneCh = make(chan struct{})
	stop, done := j.stopCh, j.doneCh
	j.mu.Unlock()
	interval := time.Duration(j.cfg.JWKSRefreshSec) * time.Second
	if interval < 30*time.Second {
		interval = 300 * time.Second
	}
	go func() {
		defer close(done)
		_ = j.verifier.Refresh()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = j.verifier.Refresh()
			case <-stop:
				return
			}
		}
	}()
}

// Close stops background JWKS refresh.
func (j *JWTAuthRuntime) Close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	if !j.started {
		j.mu.Unlock()
		return
	}
	j.started = false
	stop, done := j.stopCh, j.doneCh
	j.mu.Unlock()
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

// Stats exposes JWKS cache/rotation and verification metrics.
func (j *JWTAuthRuntime) Stats() jwtauth.Stats {
	if j == nil || j.verifier == nil {
		return jwtauth.Stats{}
	}
	st := j.verifier.Stats()
	st.RefreshSec = int64(j.cfg.JWKSRefreshSec)
	return st
}

// Config returns the effective JWT auth config.
func (j *JWTAuthRuntime) Config() config.JWTAuthConfig {
	if j == nil {
		return config.JWTAuthConfig{}
	}
	return j.cfg
}

// Validate verifies a JWT and maps its claims into a pseudo API key record used by routing/quotas.
func (j *JWTAuthRuntime) Validate(token string) (APIKeyRecord, error) {
	if j == nil || j.verifier == nil {
		return APIKeyRecord{}, errors.New("JWT 认证未启用")
	}
	claims, err := j.verifier.Verify(token)
	if err != nil {
		return APIKeyRecord{}, err
	}
	username := claims.StringClaim(j.cfg.UserClaim)
	if username == "" {
		username = claims.Subject
	}
	if username == "" || len([]rune(username)) > 128 || strings.ContainsAny(username, "\r\n\t") {
		return APIKeyRecord{}, errors.New("JWT 缺少有效用户标识")
	}
	groups := claims.GroupsClaim(j.cfg.GroupsClaim)
	if len(j.cfg.AllowedGroups) > 0 {
		allowed := false
		for _, g := range groups {
			for _, want := range j.cfg.AllowedGroups {
				if strings.EqualFold(strings.TrimSpace(g), strings.TrimSpace(want)) {
					allowed = true
					break
				}
			}
			if allowed {
				break
			}
		}
		if !allowed {
			return APIKeyRecord{}, errors.New("JWT 用户组不在允许范围内")
		}
	}
	models := stringListClaim(claims.Raw, j.cfg.ModelsClaim)
	if len(j.cfg.AllowedModels) > 0 {
		if len(models) == 0 {
			models = append([]string(nil), j.cfg.AllowedModels...)
		} else {
			// Intersect token-requested models with the configured allowlist.
			filtered := make([]string, 0, len(models))
			for _, m := range models {
				if stringInFold(j.cfg.AllowedModels, m) {
					filtered = append(filtered, m)
				}
			}
			models = filtered
			if len(models) == 0 {
				return APIKeyRecord{}, ErrJWTNoModels
			}
		}
	}
	team := claims.StringClaim(j.cfg.TeamClaim)
	if team == "" {
		team = j.cfg.DefaultTeam
	}
	org := claims.StringClaim(j.cfg.OrgClaim)
	now := time.Now().UnixMilli()
	return APIKeyRecord{
		ID: "jwt:" + username, Name: username, Team: team, Org: org, Models: models,
		CreatedAt: now, LastUsedAt: now, Active: true,
	}, nil
}
