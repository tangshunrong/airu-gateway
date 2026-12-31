package app

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

// Watchdog 进程内看门狗：监控调度延迟与内存占用，连续异常触发自愈退出。
type Watchdog struct {
	mu            sync.Mutex
	g             *Gateway
	onFatal       func(reason string)
	started       bool
	stopped       bool
	startedAt     int64
	intervalMs    float64
	maxRssMb      float64
	lagWarnMs     float64
	threshold     int
	lastLagMs     float64
	windowMaxLag  float64
	lastWinMaxLag float64
	rssMb         float64
	heapUsedMb    float64
	heapTotalMb   float64
	streak        int
	issues        []string
	lastCheckAt   int64
	fatal         bool
	warned        bool
	stopCh        chan struct{}
}

func NewWatchdog(g *Gateway, onFatal func(reason string)) *Watchdog {
	wd := &Watchdog{
		g: g, onFatal: onFatal,
		intervalMs: 2000, maxRssMb: 2048, lagWarnMs: 1500, threshold: 3,
		issues: []string{}, stopCh: make(chan struct{}),
	}
	return wd
}

func (wd *Watchdog) UpdateConfig() {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	cfg := wd.g.Config()
	if cfg != nil {
		wd.intervalMs = cfg.Watchdog.IntervalMs
		wd.maxRssMb = cfg.Watchdog.MaxRssMb
		wd.lagWarnMs = cfg.Watchdog.EventLoopLagWarnMs
		wd.threshold = int(cfg.Watchdog.UnhealthyThreshold)
	}
}

func (wd *Watchdog) UpdateThresholdsOnly() {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	cfg := wd.g.Config()
	if cfg != nil {
		wd.maxRssMb = cfg.Watchdog.MaxRssMb
		wd.lagWarnMs = cfg.Watchdog.EventLoopLagWarnMs
		wd.threshold = int(cfg.Watchdog.UnhealthyThreshold)
	}
}

func readRSSMb() (rss, heapUsed, heapTotal float64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	heapUsed = util.Round(float64(ms.HeapAlloc)/1048576, 1)
	heapTotal = util.Round(float64(ms.Sys)/1048576, 1)
	// Linux: /proc/self/statm 第二列为常驻页数
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 2 {
			if pages, err := strconv.ParseFloat(fields[1], 64); err == nil {
				return util.Round(pages*float64(os.Getpagesize())/1048576, 1), heapUsed, heapTotal
			}
		}
	}
	return util.Round(float64(ms.Sys)/1048576, 1), heapUsed, heapTotal
}

func (wd *Watchdog) Start() {
	wd.mu.Lock()
	if wd.started || wd.stopped {
		wd.mu.Unlock()
		return
	}
	wd.started = true
	wd.startedAt = time.Now().UnixMilli()
	wd.mu.Unlock()
	wd.UpdateConfig()
	wd.sampleUsage()
	go wd.probeLoop()
	go wd.checkLoop()
}

func (wd *Watchdog) Stop() {
	wd.mu.Lock()
	if wd.stopped {
		wd.mu.Unlock()
		return
	}
	wd.stopped = true
	close(wd.stopCh)
	wd.mu.Unlock()
}

func (wd *Watchdog) sampleUsage() {
	rss, used, total := readRSSMb()
	wd.mu.Lock()
	wd.rssMb, wd.heapUsedMb, wd.heapTotalMb = rss, used, total
	wd.mu.Unlock()
}

func (wd *Watchdog) probeLoop() {
	const probe = 500 * time.Millisecond
	for {
		start := time.Now()
		timer := time.NewTimer(probe)
		select {
		case <-wd.stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}
		lag := time.Since(start) - probe
		if lag < 0 {
			lag = 0
		}
		wd.mu.Lock()
		wd.lastLagMs = float64(lag.Milliseconds())
		if wd.lastLagMs > wd.windowMaxLag {
			wd.windowMaxLag = wd.lastLagMs
		}
		wd.mu.Unlock()
	}
}

func (wd *Watchdog) checkLoop() {
	for {
		wd.UpdateThresholdsOnly()
		wd.mu.Lock()
		interval := wd.intervalMs
		wd.mu.Unlock()
		if interval < 500 {
			interval = 500
		}
		timer := time.NewTimer(time.Duration(interval) * time.Millisecond)
		select {
		case <-wd.stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}
		wd.check()
	}
}

func (wd *Watchdog) check() {
	wd.UpdateThresholdsOnly()
	wd.sampleUsage()
	now := time.Now().UnixMilli()
	wd.mu.Lock()
	if wd.stopped || wd.fatal {
		wd.mu.Unlock()
		return
	}
	wd.lastCheckAt = now
	wd.lastWinMaxLag = wd.windowMaxLag
	wd.windowMaxLag = 0
	issues := []string{}
	if wd.lastWinMaxLag >= wd.lagWarnMs {
		issues = append(issues, fmt.Sprintf("事件循环延迟 %.0fms ≥ %s ms", wd.lastWinMaxLag, util.FormatNumber(wd.lagWarnMs)))
	}
	if wd.maxRssMb > 0 && wd.rssMb > wd.maxRssMb {
		issues = append(issues, fmt.Sprintf("内存 RSS %s MB 超过上限 %s MB", util.FormatNumber(wd.rssMb), util.FormatNumber(wd.maxRssMb)))
	}
	wd.issues = issues
	if len(issues) > 0 {
		wd.streak++
		warn := false
		if !wd.warned {
			wd.warned = true
			warn = true
		}
		streak := wd.streak
		threshold := wd.threshold
		fatal := streak >= threshold
		if fatal {
			wd.fatal = true
		}
		wd.mu.Unlock()
		if warn {
			wd.g.Logger.Watchdog("warn", fmt.Sprintf("[看门狗] 检测到异常（%s），连续 %d/%d 次", strings.Join(issues, "；"), streak, threshold))
		}
		if fatal {
			reason := fmt.Sprintf("连续 %d 次检测异常：%s", streak, strings.Join(issues, "；"))
			wd.g.Logger.Watchdog("error", "[看门狗] "+reason+"，触发自愈重启")
			if wd.onFatal != nil {
				go wd.onFatal(reason)
			}
		}
		return
	}
	wasWarned := wd.warned || wd.streak > 0
	wd.streak = 0
	wd.warned = false
	wd.mu.Unlock()
	if wasWarned {
		wd.g.Logger.Watchdog("info", "[看门狗] 指标已恢复正常")
	}
}

func (wd *Watchdog) Health() map[string]any {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	issues := make([]string, len(wd.issues))
	copy(issues, wd.issues)
	ok := !wd.fatal && wd.streak < wd.threshold
	return map[string]any{
		"ok": ok, "enabled": true, "issues": issues,
		"unhealthyStreak": wd.streak, "unhealthyThreshold": wd.threshold,
		"intervalMs":     wd.intervalMs,
		"eventLoopLagMs": util.Round(wd.lastWinMaxLag, 1),
		"lastProbeLagMs": util.Round(wd.lastLagMs, 1),
		"rssMb":          wd.rssMb, "heapUsedMb": wd.heapUsedMb, "heapTotalMb": wd.heapTotalMb,
		"maxRssMb": wd.maxRssMb, "eventLoopLagWarnMs": wd.lagWarnMs,
		"lastCheckAt": wd.lastCheckAt, "startedAt": wd.startedAt,
		"fatalTriggered": wd.fatal,
	}
}

var _ = config.DefaultConfig
