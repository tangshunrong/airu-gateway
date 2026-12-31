package config

import (
	"math"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/prom"
)

func targetHostOf(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[:i]
	}
	if strings.HasPrefix(s, "[") {
		if end := strings.Index(s, "]"); end > 0 {
			return s[:end+1]
		}
	}
	if strings.Count(s, ":") == 1 {
		if i := strings.LastIndex(s, ":"); i > 0 {
			return s[:i]
		}
	}
	return s
}

// EffectiveMachineCount 解析服务实例背后的机器数（按机器维度计算动态连接池/排队阈值用）：
//  1. 实例显式配置的 machineCount（1–1000）；
//  2. 未配置时按 monitor.npuTarget 展开后的不同主机数（忽略端口，如 4 个 target = 4 台机器）；
//  3. 都没有时按 1 台。
func EffectiveMachineCount(up *Upstream) int {
	if up == nil {
		return 1
	}
	if !math.IsNaN(up.MachineCount) && up.MachineCount >= 1 {
		n := int(math.Trunc(up.MachineCount))
		if n < 1 {
			n = 1
		}
		return n
	}
	raw := strings.TrimSpace(up.Monitor.NpuTarget)
	if raw != "" {
		if list, err := prom.ParseTargetList(raw); err == nil && len(list) > 0 {
			hosts := map[string]bool{}
			for _, t := range list {
				if h := targetHostOf(t); h != "" {
					hosts[h] = true
				}
			}
			if len(hosts) > 0 {
				return len(hosts)
			}
		}
	}
	return 1
}
