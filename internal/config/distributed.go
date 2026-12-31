package config

import "strings"

// DistributedConfig enables Redis-backed shared state for multi-replica rate limits, quotas and budgets.
type DistributedConfig struct {
	Enabled            bool     `json:"enabled"`
	Backend            string   `json:"backend"` // redis
	RedisAddr          string   `json:"redisAddr"`
	RedisAddrs         []string `json:"redisAddrs,omitempty"`
	RedisCluster       bool     `json:"redisCluster,omitempty"`
	RedisSentinelAddrs []string `json:"redisSentinelAddrs,omitempty"`
	RedisMasterName    string   `json:"redisMasterName,omitempty"`
	RedisPassword      string   `json:"redisPassword,omitempty"`
	RedisDB            float64  `json:"redisDb"`
	RedisTLS           bool     `json:"redisTls,omitempty"`
	RedisTLSCAFile     string   `json:"redisTlsCaFile,omitempty"`
	RedisTLSSkipVerify bool     `json:"redisTlsSkipVerify,omitempty"`
	RedisTLSServerName string   `json:"redisTlsServerName,omitempty"`
	KeyPrefix          string   `json:"keyPrefix"`
	TimeoutMs          float64  `json:"timeoutMs"`
	FailOpen           bool     `json:"failOpen"`
	LeaseTtlSec        float64  `json:"leaseTtlSec"`
}

func DefaultDistributed() DistributedConfig {
	return DistributedConfig{
		Enabled: false, Backend: "redis", RedisAddr: "", RedisDB: 0, KeyPrefix: "airu:",
		TimeoutMs: 1500, FailOpen: true, LeaseTtlSec: 3600,
	}
}

func normalizeDistributed(raw any) DistributedConfig {
	d := DefaultDistributed()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := DistributedConfig{
		Enabled: d.Enabled, Backend: strings.ToLower(strings.TrimSpace(toStr(src["backend"]))),
		RedisAddr: strings.TrimSpace(toStr(src["redisAddr"])), RedisAddrs: normalizeStringSliceRaw(src["redisAddrs"]),
		RedisSentinelAddrs: normalizeStringSliceRaw(src["redisSentinelAddrs"]),
		RedisMasterName:    strings.TrimSpace(toStr(src["redisMasterName"])),
		RedisPassword:      toStr(src["redisPassword"]),
		RedisDB:            numOr(src["redisDb"], d.RedisDB), RedisTLSCAFile: strings.TrimSpace(toStr(src["redisTlsCaFile"])),
		RedisTLSServerName: strings.TrimSpace(toStr(src["redisTlsServerName"])),
		KeyPrefix:          strings.TrimSpace(toStr(src["keyPrefix"])),
		TimeoutMs:          numOr(src["timeoutMs"], d.TimeoutMs), FailOpen: d.FailOpen, LeaseTtlSec: numOr(src["leaseTtlSec"], d.LeaseTtlSec),
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if v, ok := src["failOpen"].(bool); ok {
		out.FailOpen = v
	}
	if v, ok := src["redisCluster"].(bool); ok {
		out.RedisCluster = v
	}
	if v, ok := src["redisTls"].(bool); ok {
		out.RedisTLS = v
	}
	if v, ok := src["redisTlsSkipVerify"].(bool); ok {
		out.RedisTLSSkipVerify = v
	}
	if out.Backend == "" {
		out.Backend = "redis"
	}
	if out.KeyPrefix == "" {
		out.KeyPrefix = d.KeyPrefix
	}
	if out.RedisDB < 0 {
		out.RedisDB = 0
	}
	if out.TimeoutMs < 100 {
		out.TimeoutMs = d.TimeoutMs
	}
	if out.TimeoutMs > 30000 {
		out.TimeoutMs = 30000
	}
	if out.LeaseTtlSec < 30 {
		out.LeaseTtlSec = d.LeaseTtlSec
	}
	if out.LeaseTtlSec > 86400 {
		out.LeaseTtlSec = 86400
	}
	return out
}

func validateDistributedConfig(cfg *Config) []string {
	d := cfg.Distributed
	if !d.Enabled {
		return nil
	}
	var errs []string
	if d.Backend != "redis" {
		errs = append(errs, "distributed.backend 目前仅支持 redis")
	}
	hasEndpoint := strings.TrimSpace(d.RedisAddr) != "" || len(d.RedisAddrs) > 0 || len(d.RedisSentinelAddrs) > 0
	if !hasEndpoint {
		errs = append(errs, "distributed.enabled=true 时必须配置 distributed.redisAddr / redisAddrs / redisSentinelAddrs")
	}
	if len(d.RedisSentinelAddrs) > 0 && strings.TrimSpace(d.RedisMasterName) == "" {
		errs = append(errs, "distributed.redisSentinelAddrs 非空时必须配置 distributed.redisMasterName")
	}
	if d.RedisCluster && d.RedisDB != 0 {
		errs = append(errs, "distributed.redisCluster=true 时 redisDb 必须为 0（Redis Cluster 仅支持 DB 0）")
	}
	if d.RedisCluster && len(d.RedisAddrs) == 0 && strings.TrimSpace(d.RedisAddr) == "" {
		errs = append(errs, "distributed.redisCluster=true 时必须配置 redisAddrs（集群种子节点）")
	}
	if d.RedisTLSSkipVerify && !d.RedisTLS {
		errs = append(errs, "distributed.redisTlsSkipVerify=true 需要同时设置 distributed.redisTls=true")
	}
	if len(d.KeyPrefix) > 128 || hasControl(d.KeyPrefix) {
		errs = append(errs, "distributed.keyPrefix 无效（最长 128 字符且不能包含控制字符）")
	}
	return errs
}
