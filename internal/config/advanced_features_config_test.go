package config

import (
	"testing"
)

func TestIdentityAndDistributedConfigValidation(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		out := map[string]any{
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "monitor": map[string]any{"vllmMode": "off"}}},
			"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	if _, err := NormalizeConfig(base(map[string]any{"oidc": map[string]any{"enabled": true}})); err == nil {
		t.Fatal("oidc enabled without issuer/clientId should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"oidc": map[string]any{"enabled": true, "issuer": "https://idp.example.com", "clientId": "cid", "defaultRole": "superuser"}})); err == nil {
		t.Fatal("oidc invalid defaultRole should fail")
	}
	cfg, err := NormalizeConfig(base(map[string]any{"oidc": map[string]any{"enabled": true, "issuer": "https://idp.example.com/", "clientId": "cid"}}))
	if err != nil || cfg.OIDC.Issuer != "https://idp.example.com" || cfg.OIDC.OrgClaim != "org" || cfg.OIDC.UsernameClaim != "preferred_username" {
		t.Fatalf("valid oidc rejected or defaults wrong: %+v err=%v", cfg.OIDC, err)
	}
	if _, err := NormalizeConfig(base(map[string]any{"ldap": map[string]any{"enabled": true, "url": "http://x", "baseDn": "dc=x", "userFilter": "(uid=x)"}})); err == nil {
		t.Fatal("invalid ldap url should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"ldap": map[string]any{"enabled": true, "url": "ldap://127.0.0.1:389", "baseDn": "dc=x", "userFilter": "(uid=x)"}})); err == nil {
		t.Fatal("ldap userFilter missing {username} should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"jwtAuth": map[string]any{"enabled": true}})); err == nil {
		t.Fatal("jwtAuth enabled without jwksUrl/hmacSecret should fail")
	}
	cfg, err = NormalizeConfig(base(map[string]any{"jwtAuth": map[string]any{"enabled": true, "hmacSecret": "s", "issuer": "https://issuer.example", "allowedModels": []any{"m1"}}}))
	if err != nil || cfg.JWTAuth.ModelsClaim != "models" || len(cfg.JWTAuth.AllowedModels) != 1 {
		t.Fatalf("valid jwtAuth rejected: %+v err=%v", cfg.JWTAuth, err)
	}
	if _, err := NormalizeConfig(base(map[string]any{"distributed": map[string]any{"enabled": true}})); err == nil {
		t.Fatal("distributed enabled without redisAddr should fail")
	}
	cfg, err = NormalizeConfig(base(map[string]any{"distributed": map[string]any{"enabled": true, "redisAddr": "127.0.0.1:6379"}}))
	if err != nil || cfg.Distributed.KeyPrefix != "airu:" || !cfg.Distributed.FailOpen {
		t.Fatalf("distributed defaults wrong: %+v err=%v", cfg.Distributed, err)
	}
	if _, err := NormalizeConfig(base(map[string]any{"auth": map[string]any{"users": []any{map[string]any{"username": "u1", "password": "weak", "role": "viewer"}}}})); err == nil {
		t.Fatal("weak local user password should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"auth": map[string]any{"users": []any{map[string]any{"username": "u1", "password": "Strong@12345", "role": "owner"}}}})); err == nil {
		t.Fatal("invalid local user role should fail")
	}
	cfg, err = NormalizeConfig(base(map[string]any{"auth": map[string]any{"users": []any{map[string]any{"username": "ops", "password": "Strong@12345", "role": "org_admin", "org": "acme", "permissions": []any{"keys:manage"}}}}}))
	if err != nil || len(cfg.Auth.Users) != 1 || cfg.Auth.Users[0].Org != "acme" {
		t.Fatalf("valid local user rejected: %+v err=%v", cfg.Auth, err)
	}
}

func TestRoutingCacheBillingConfigValidation(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		out := map[string]any{
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "monitor": map[string]any{"vllmMode": "off"}}},
			"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	if _, err := NormalizeConfig(base(map[string]any{"scheduler": map[string]any{"smartRouting": map[string]any{"outlierErrorRate": 150}}})); err == nil {
		t.Fatal("outlierErrorRate > 100 should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "maxRpm": -1, "monitor": map[string]any{"vllmMode": "off"}}}})); err == nil {
		t.Fatal("negative maxRpm should fail")
	}
	// Canary upstream subset validation.
	badCanary := map[string]any{
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "canary": map[string]any{"enabled": true, "percent": 10, "upstreams": []any{"u2"}}}},
	}
	if _, err := NormalizeConfig(badCanary); err == nil {
		t.Fatal("canary upstream outside model upstreams should fail")
	}
	cfg, err := NormalizeConfig(base(map[string]any{
		"scheduler":     map[string]any{"smartRouting": map[string]any{"latencyWeight": 0.5, "outlierEnabled": true, "outlierWindow": 10}},
		"upstreams":     []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "maxRpm": 100, "maxConcurrency": 5, "requestTimeoutMs": 500, "inputCostPer1M": 1, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":        []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "cachedInputPricePer1M": 0.1, "audioInputPricePer1M": 2, "audioOutputPricePer1M": 3, "imagePrice": 0.01}},
		"cache":         map[string]any{"enabled": true, "semantic": map[string]any{"enabled": true, "mode": "http", "embeddingUrl": "http://embed.example/v1/embeddings"}},
		"guardrails":    map[string]any{"enabled": true, "moderation": map[string]any{"enabled": true, "url": "http://mod.example/moderate", "checkOutput": true}},
		"teams":         []any{map[string]any{"name": "team-a", "org": "acme"}},
		"organizations": []any{map[string]any{"name": "acme", "dailyBudgetUsd": 10}},
		"billing":       map[string]any{"taxRatePercent": 6, "webhook": map[string]any{"enabled": true, "url": "https://billing.example/hook"}},
	}))
	if err != nil {
		t.Fatalf("valid advanced config rejected: %v", err)
	}
	if cfg.Scheduler.SmartRouting.LatencyWeight != 0.5 || !cfg.Scheduler.SmartRouting.OutlierEnabled || cfg.Scheduler.SmartRouting.OutlierWindow != 10 {
		t.Fatalf("smart routing normalize wrong: %+v", cfg.Scheduler.SmartRouting)
	}
	if cfg.Upstreams[0].MaxRPM != 100 || cfg.Upstreams[0].MaxConcurrency != 5 || cfg.Upstreams[0].RequestTimeoutMs == nil || *cfg.Upstreams[0].RequestTimeoutMs != 500 {
		t.Fatalf("upstream routing fields wrong: %+v", cfg.Upstreams[0])
	}
	if cfg.Models[0].CachedInputPricePer1M == nil || *cfg.Models[0].CachedInputPricePer1M != 0.1 || cfg.Models[0].ImagePrice != 0.01 {
		t.Fatalf("model itemized pricing wrong: %+v", cfg.Models[0])
	}
	if !cfg.Cache.Semantic.Enabled || cfg.Cache.Semantic.Mode != "http" || !cfg.Guardrails.Moderation.Enabled || !cfg.Guardrails.Moderation.CheckOutput {
		t.Fatalf("cache/moderation config wrong")
	}
	if cfg.Billing.TaxRatePercent != 6 || !cfg.Billing.Webhook.Enabled || cfg.Teams[0].Org != "acme" || len(cfg.Organizations) != 1 {
		t.Fatalf("billing/org config wrong: %+v", cfg.Billing)
	}
	if _, err := NormalizeConfig(base(map[string]any{
		"teams":         []any{map[string]any{"name": "t", "org": "unknown"}},
		"organizations": []any{map[string]any{"name": "acme"}},
	})); err == nil {
		t.Fatal("team referencing unknown org should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"cache": map[string]any{"enabled": true, "semantic": map[string]any{"enabled": true, "mode": "http"}}})); err == nil {
		t.Fatal("semantic http mode without embeddingUrl should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"guardrails": map[string]any{"moderation": map[string]any{"enabled": true, "url": "ftp://x"}}})); err == nil {
		t.Fatal("invalid moderation url should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"billing": map[string]any{"webhook": map[string]any{"enabled": true, "url": "ftp://x"}}})); err == nil {
		t.Fatal("invalid billing webhook url should fail")
	}
}

func TestV3ConfigValidation(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		out := map[string]any{
			"upstreams": []any{
				map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "monitor": map[string]any{"vllmMode": "off"}},
			},
			"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	if c, err := NormalizeConfig(base(map[string]any{"modelDiscovery": map[string]any{"enabled": true, "intervalMs": 10}})); err != nil || c.ModelDiscovery.IntervalMs != 1000 {
		t.Fatalf("intervalMs below 1000 should clamp to 1000: %v %v", err, c)
	}
	if _, err := NormalizeConfig(base(map[string]any{"mfaPolicy": map[string]any{"enforce": true, "roles": []any{"root"}}})); err == nil {
		t.Fatal("invalid mfaPolicy role should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"scheduler": map[string]any{"smartRouting": map[string]any{"sloWeight": 500}}})); err == nil {
		t.Fatal("sloWeight out of range should fail")
	}
	if c, err := NormalizeConfig(base(map[string]any{"scheduler": map[string]any{"hedging": map[string]any{"enabled": true, "maxParallel": 9}}})); err != nil || c.Scheduler.Hedging.MaxParallel != 4 {
		t.Fatalf("hedging maxParallel > 4 should clamp to 4: %v %v", err, c)
	}
	if _, err := NormalizeConfig(base(map[string]any{"organizations": []any{map[string]any{"name": "acme", "rateLimit": map[string]any{"rpm": -1}}}})); err == nil {
		t.Fatal("negative org rateLimit should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"jwtAuth": map[string]any{"enabled": true, "hmacSecret": "s", "jwksRefreshSec": 5}})); err == nil {
		t.Fatal("jwksRefreshSec below 30 should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "canary": map[string]any{"enabled": true, "percent": 10, "upstreams": []any{"u1"}, "stickyBy": "header"}}}})); err == nil {
		t.Fatal("canary stickyBy=header without header should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "regions": []any{"bad region"}}}})); err == nil {
		t.Fatal("invalid region name should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "costRouting": map[string]any{"enabled": true, "simpleUpstreams": []any{"u2"}}}}})); err == nil {
		t.Fatal("costRouting upstream outside model should fail")
	}
	// Cross-org route -> upstream reference must fail.
	cross := map[string]any{
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "org": "acme", "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u2", "name": "U2", "baseUrl": "https://u2.example.com", "org": "beta", "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models":        []any{map[string]any{"name": "m1", "upstreams": []any{"u1", "u2"}, "org": "acme"}},
		"organizations": []any{map[string]any{"name": "acme"}, map[string]any{"name": "beta"}},
	}
	if _, err := NormalizeConfig(cross); err == nil {
		t.Fatal("org model referencing other org upstream should fail")
	}
	// Valid v3 config normalizes defaults.
	cfg, err := NormalizeConfig(base(map[string]any{
		"modelDiscovery": map[string]any{"enabled": true},
		"mfaPolicy":      map[string]any{"enforce": true, "roles": []any{"admin"}},
		"scheduler": map[string]any{
			"smartRouting": map[string]any{"sloWeight": 1.5, "sloAutoWeight": true, "sloMinSamples": 4},
			"hedging":      map[string]any{"enabled": true, "delayMs": 120, "maxParallel": 3},
		},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "region": "east", "latencySloMs": 800, "monitor": map[string]any{"vllmMode": "off"}}},
		"models": []any{map[string]any{
			"name": "m1", "upstreams": []any{"u1"}, "regions": []any{"east", "west"},
			"canary":      map[string]any{"enabled": true, "percent": 10, "upstreams": []any{"u1"}, "stickyBy": "team"},
			"costRouting": map[string]any{"enabled": true, "simpleUpstreams": []any{"u1"}},
		}},
	}))
	if err != nil {
		t.Fatalf("valid v3 config rejected: %v", err)
	}
	if !cfg.ModelDiscovery.Enabled || !cfg.MFAPolicy.Enforce || cfg.Scheduler.SmartRouting.SloWeight != 1.5 || !cfg.Scheduler.Hedging.Enabled || cfg.Scheduler.Hedging.MaxParallel != 3 {
		t.Fatalf("v3 defaults/config wrong: %+v %+v %+v", cfg.ModelDiscovery, cfg.Scheduler.SmartRouting, cfg.Scheduler.Hedging)
	}
	if cfg.Upstreams[0].Region != "east" || cfg.Upstreams[0].LatencySloMs != 800 || cfg.Models[0].Canary.StickyBy != "team" || len(cfg.Models[0].Regions) != 2 {
		t.Fatalf("v3 model/upstream fields wrong: %+v %+v", cfg.Upstreams[0], cfg.Models[0])
	}
}

func TestV4ConfigValidation(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		out := map[string]any{
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "monitor": map[string]any{"vllmMode": "off"}}},
			"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	if _, err := NormalizeConfig(base(map[string]any{"cache": map[string]any{"enabled": true, "encrypt": true}})); err == nil {
		t.Fatal("cache.encrypt without encryption should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "cacheTtlMs": 50}}})); err == nil {
		t.Fatal("cacheTtlMs below 100 should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"distributed": map[string]any{"enabled": true, "redisAddr": "127.0.0.1:6379", "redisTlsSkipVerify": true}})); err == nil {
		t.Fatal("redisTlsSkipVerify without redisTls should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"distributed": map[string]any{"enabled": true, "redisAddr": "127.0.0.1:6379", "redisCluster": true, "redisDb": 1}})); err == nil {
		t.Fatal("cluster with db != 0 should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"distributed": map[string]any{"enabled": true, "redisSentinelAddrs": []any{"127.0.0.1:26379"}}})); err == nil {
		t.Fatal("sentinel without masterName should fail")
	}
	if c, err := NormalizeConfig(base(map[string]any{"cluster": map[string]any{"enabled": true, "syncIntervalMs": 5000, "leaderTtlSec": 1}})); err != nil || c.Cluster.LeaderTtlSec != 5 {
		t.Fatalf("cluster leaderTtlSec below 5 should clamp to 5: err=%v ttl=%v", err, c)
	}
	if _, err := NormalizeConfig(base(map[string]any{"cache": map[string]any{
		"enabled": true, "semantic": map[string]any{"enabled": true, "mode": "http", "embeddingProviders": []any{map[string]any{"mode": "http", "url": "ftp://bad"}}},
	}})); err == nil {
		t.Fatal("invalid embedding provider URL should fail")
	}
	if _, err := NormalizeConfig(base(map[string]any{"cache": map[string]any{
		"enabled": true, "semantic": map[string]any{"enabled": true, "mode": "local", "rerank": map[string]any{"enabled": true, "url": "not-a-url"}},
	}})); err == nil {
		t.Fatal("invalid rerank URL should fail")
	}
	// Valid configuration with the new fields normalizes.
	cfg, err := NormalizeConfig(base(map[string]any{
		"cache": map[string]any{
			"enabled": true, "encrypt": true, "redisCluster": true, "redisAddrs": []any{"10.0.0.1:6379", "10.0.0.2:6379"},
			"semantic": map[string]any{
				"enabled": true, "mode": "http",
				"embeddingProviders": []any{
					map[string]any{"mode": "local"},
					map[string]any{"mode": "http", "url": "https://embed.example.com/v1/embeddings", "model": "e1", "apiKey": "k"},
				},
				"rerank": map[string]any{"enabled": true, "url": "https://rerank.example.com/rerank", "topK": 3, "minScore": 0.2, "candidateThreshold": 0.1},
			},
		},
		"encryption": map[string]any{"enabled": true, "keySource": "local"},
		"distributed": map[string]any{
			"enabled": true, "redisSentinelAddrs": []any{"10.0.0.10:26379"}, "redisMasterName": "mymaster",
			"redisTls": true, "redisTlsCaFile": "/etc/ssl/redis-ca.pem", "redisTlsServerName": "redis.local",
		},
		"cluster": map[string]any{"enabled": true, "syncIntervalMs": 5000, "leaderElection": true, "leaderTtlSec": 20},
		"models":  []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "cacheTtlMs": 5000}},
	}))
	if err != nil {
		t.Fatalf("valid v4 config rejected: %v", err)
	}
	if !cfg.Cache.Encrypt || !cfg.Cache.RedisCluster || len(cfg.Cache.RedisAddrs) != 2 || len(cfg.Cache.Semantic.EmbeddingProviders) != 2 || !cfg.Cache.Semantic.Rerank.Enabled || cfg.Cache.Semantic.Rerank.TopK != 3 {
		t.Fatalf("cache/semantic v4 normalization wrong: %+v", cfg.Cache)
	}
	if !cfg.Distributed.RedisTLS || cfg.Distributed.RedisMasterName != "mymaster" || cfg.Distributed.RedisTLSServerName != "redis.local" {
		t.Fatalf("distributed TLS/sentinel normalization wrong: %+v", cfg.Distributed)
	}
	if !cfg.Cluster.LeaderElection || cfg.Cluster.LeaderTtlSec != 20 || cfg.Models[0].CacheTtlMs != 5000 {
		t.Fatalf("cluster/model v4 normalization wrong: %+v %+v", cfg.Cluster, cfg.Models[0])
	}
}
