package app

import "github.com/tangshunrong/airu-gateway/internal/config"

func cacheTestConfig(ttlMs float64, maxEntries float64) config.CacheConfig {
	return config.CacheConfig{Enabled: true, TtlMs: ttlMs, MaxEntries: maxEntries, MaxBodyBytes: 1048576}
}
