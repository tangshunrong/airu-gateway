package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

func envInt(name string, def, min, max int64) int64 {
	raw := os.Getenv(name)
	if raw == "" {
		return def
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return def
	}
	if n < min {
		return min
	}
	if n > max {
		return max
	}
	return n
}

func supervisorLog(msg string) {
	fmt.Printf("[%s] [看门狗] %s\n", util.FormatLocalTime(time.Now().UnixMilli()), msg)
}

func healthHostFor(host string) string {
	if host == "" || host == "0.0.0.0" {
		return "127.0.0.1"
	}
	if host == "::" || host == "[::]" {
		return "::1"
	}
	return host
}

func checkHealth(host string, port int, timeoutMs int64) (bool, string) {
	client := &http.Client{Timeout: time.Duration(timeoutMs) * time.Millisecond}
	resp, err := client.Get(fmt.Sprintf("http://%s/healthz", joinHostPort(host, port)))
	if err != nil {
		msg := err.Error()
		if strings.Contains(strings.ToLower(msg), "timeout") || strings.Contains(msg, "deadline") {
			msg = fmt.Sprintf("健康检查超时（%dms）", timeoutMs)
		}
		return false, msg
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	issues := []string{}
	if worker, ok := parsed["worker"].(map[string]any); ok {
		if arr, ok := worker["issues"].([]any); ok {
			for _, x := range arr {
				if s, ok := x.(string); ok {
					issues = append(issues, s)
				}
			}
		}
	}
	okVal, _ := parsed["ok"].(bool)
	if okVal && resp.StatusCode == 200 {
		return true, ""
	}
	if sd, _ := parsed["shuttingDown"].(bool); sd {
		reason, _ := parsed["shutdownReason"].(string)
		return false, fmt.Sprintf("服务正在停止（%s）", reason)
	}
	if len(issues) > 0 {
		return false, strings.Join(issues, "；")
	}
	return false, ""
}

func joinHostPort(host string, port int) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return host + ":" + strconv.Itoa(port)
}

type supervisorState struct {
	mu sync.Mutex

	statePath string
	host      string
	port      int
	dataDir   string

	supervisorPid     int
	workerPid         any
	restarts          int64
	startedAt         int64
	lastRestartAt     int64
	lastRestartReason string
	lastExit          map[string]any
	intervalMs        int64
	timeoutMs         int64
	failuresLimit     int64
	stoppedAt         int64
}

func (s *supervisorState) writeState() {
	s.mu.Lock()
	obj := map[string]any{
		"supervisorPid": s.supervisorPid, "workerPid": s.workerPid, "host": s.host, "port": s.port,
		"restarts": s.restarts, "startedAt": s.startedAt, "lastRestartAt": s.lastRestartAt,
		"lastRestartReason": s.lastRestartReason, "lastExit": s.lastExit,
		"intervalMs": s.intervalMs, "timeoutMs": s.timeoutMs, "failuresLimit": s.failuresLimit,
		"stoppedAt": s.stoppedAt,
	}
	s.mu.Unlock()
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	_ = os.MkdirAll(s.dataDir, 0o755)
	tmp := fmt.Sprintf("%s.tmp-%d", s.statePath, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err == nil {
		_ = os.Rename(tmp, s.statePath)
	}
}

// RunSupervisor 内置守护进程（--daemon）：父进程看护工作进程并探活重启。
func RunSupervisor(execPath string, forwardedArgs []string, host string, port int, dataDir string) {
	intervalMs := envInt("AIRU_WATCHDOG_INTERVAL_MS", 2000, 300, 60000)
	timeoutMs := envInt("AIRU_WATCHDOG_TIMEOUT_MS", 1500, 200, 30000)
	failuresLimit := envInt("AIRU_WATCHDOG_FAILURES", 3, 1, 50)
	graceMs := envInt("AIRU_WATCHDOG_GRACE_MS", 10000, 1000, 120000)
	killWaitMs := envInt("AIRU_WATCHDOG_KILL_WAIT_MS", 5000, 500, 60000)
	healthHost := healthHostFor(host)
	state := &supervisorState{
		statePath: filepath.Join(dataDir, "supervisor.json"),
		host:      host, port: port, dataDir: dataDir,
		supervisorPid: os.Getpid(), startedAt: time.Now().UnixMilli(),
		intervalMs: intervalMs, timeoutMs: timeoutMs, failuresLimit: failuresLimit,
	}
	state.workerPid = nil
	state.lastExit = nil

	var mu sync.Mutex
	var child *exec.Cmd
	var childDone chan struct{}
	var spawnedAt int64
	var shuttingDown bool
	var healthFails int64
	var restartTimer *time.Timer
	var rapidRestarts int
	var healthTicker *time.Ticker
	var healthStop = make(chan struct{})
	var spawnWorker func(reason string)

	scheduleRespawn := func(reason string, livedMs int64) {
		mu.Lock()
		if shuttingDown || restartTimer != nil {
			mu.Unlock()
			return
		}
		var delay time.Duration
		if livedMs > 0 && livedMs < 10000 {
			if rapidRestarts < 5 {
				rapidRestarts++
			}
			delay = time.Duration(500*(1<<rapidRestarts)) * time.Millisecond
			if delay > 10*time.Second {
				delay = 10 * time.Second
			}
		} else {
			rapidRestarts = 0
			delay = 800 * time.Millisecond
		}
		state.mu.Lock()
		state.restarts++
		state.lastRestartAt = time.Now().UnixMilli()
		state.lastRestartReason = reason
		state.mu.Unlock()
		state.writeState()
		supervisorLog(fmt.Sprintf("准备重启工作进程（原因：%s；%dms 后启动，累计第 %d 次重启）", reason, delay.Milliseconds(), state.restarts))
		restartTimer = time.AfterFunc(delay, func() {
			mu.Lock()
			restartTimer = nil
			mu.Unlock()
			spawnWorker("自动重启")
		})
		mu.Unlock()
	}

	spawnWorker = func(reason string) {
		mu.Lock()
		if shuttingDown {
			mu.Unlock()
			return
		}
		mu.Unlock()
		args := append(append([]string{}, forwardedArgs...), "--worker")
		cmd := exec.Command(execPath, args...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Stdin = os.Stdin
		cmd.Env = append(os.Environ(), "AIRU_SUPERVISED=1", fmt.Sprintf("AIRU_SUPERVISOR_PID=%d", os.Getpid()))
		if err := cmd.Start(); err != nil {
			supervisorLog(fmt.Sprintf("启动工作进程失败：%v", err))
			scheduleRespawn(fmt.Sprintf("启动失败：%v", err), 0)
			return
		}
		done := make(chan struct{})
		mu.Lock()
		child = cmd
		childDone = done
		spawnedAt = time.Now().UnixMilli()
		healthFails = 0
		mu.Unlock()
		state.mu.Lock()
		state.workerPid = cmd.Process.Pid
		state.mu.Unlock()
		state.writeState()
		supervisorLog(fmt.Sprintf("已启动工作进程 PID %d（%s；健康检查 http://%s:%d/healthz，每 %dms，连续失败 %d 次重启）",
			cmd.Process.Pid, reason, healthHost, port, intervalMs, failuresLimit))
		go func(proc *exec.Cmd, doneCh chan struct{}) {
			err := proc.Wait()
			lived := time.Now().UnixMilli() - spawnedAt
			code := 0
			signalText := ""
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
					if code < 0 {
						code = 0
						if ee.ProcessState != nil {
							signalText = ee.ProcessState.String()
						}
					}
				} else {
					code = 1
				}
			}
			mu.Lock()
			isCurrent := child == proc
			if isCurrent {
				child = nil
				close(doneCh)
			}
			shutting := shuttingDown
			mu.Unlock()
			if !isCurrent {
				return
			}
			state.mu.Lock()
			state.workerPid = nil
			state.lastExit = map[string]any{"code": code, "signal": signalText, "at": time.Now().UnixMilli(), "livedMs": lived}
			state.mu.Unlock()
			state.writeState()
			if shutting {
				return
			}
			supervisorLog(fmt.Sprintf("工作进程 PID %d 已退出（code=%d，运行 %ds）", proc.Process.Pid, code, lived/1000))
			scheduleRespawn(fmt.Sprintf("工作进程退出（code=%d）", code), lived)
		}(cmd, done)
	}

	killWorker := func(proc *exec.Cmd, doneCh chan struct{}, reason string) {
		if proc == nil || proc.Process == nil {
			return
		}
		if runtime.GOOS == "windows" {
			// Windows 不支持 POSIX 信号，直接终止卡死的工作进程
			_ = proc.Process.Kill()
			select {
			case <-doneCh:
			case <-time.After(2 * time.Second):
			}
			return
		}
		_ = proc.Process.Signal(os.Interrupt)
		select {
		case <-doneCh:
			return
		case <-time.After(time.Duration(killWaitMs) * time.Millisecond):
			supervisorLog(fmt.Sprintf("工作进程 PID %d 在 %ds 内未退出，发送 SIGKILL（%s）", proc.Process.Pid, killWaitMs/1000, reason))
			_ = proc.Process.Kill()
		}
	}

	healthLoop := func() {
		mu.Lock()
		proc := child
		doneCh := childDone
		spawned := spawnedAt
		shutting := shuttingDown
		mu.Unlock()
		if shutting || proc == nil {
			return
		}
		if time.Now().UnixMilli()-spawned < graceMs {
			return
		}
		ok, detail := checkHealth(healthHost, port, timeoutMs)
		mu.Lock()
		if shuttingDown || child != proc {
			mu.Unlock()
			return
		}
		if ok {
			if healthFails > 0 {
				supervisorLog(fmt.Sprintf("工作进程 PID %d 健康检查已恢复", proc.Process.Pid))
			}
			healthFails = 0
			mu.Unlock()
			return
		}
		healthFails++
		fails := healthFails
		mu.Unlock()
		detailPart := ""
		if detail != "" {
			detailPart = "：" + detail
		}
		supervisorLog(fmt.Sprintf("工作进程 PID %d 健康检查失败（%d/%d）%s", proc.Process.Pid, fails, failuresLimit, detailPart))
		if fails >= failuresLimit {
			mu.Lock()
			healthFails = 0
			mu.Unlock()
			reason := fmt.Sprintf("连续 %d 次健康检查失败%s", failuresLimit, detailPart)
			supervisorLog(fmt.Sprintf("触发看门狗自愈：重启工作进程 PID %d（%s）", proc.Process.Pid, reason))
			go killWorker(proc, doneCh, reason)
		}
	}

	shutdown := func(sig string) {
		mu.Lock()
		if shuttingDown {
			if child != nil && child.Process != nil {
				_ = child.Process.Kill()
			}
			mu.Unlock()
			return
		}
		shuttingDown = true
		proc := child
		doneCh := childDone
		timer := restartTimer
		restartTimer = nil
		mu.Unlock()
		supervisorLog(fmt.Sprintf("收到 %s，正在停止工作进程…", sig))
		close(healthStop)
		if healthTicker != nil {
			healthTicker.Stop()
		}
		if timer != nil {
			timer.Stop()
		}
		finish := func() {
			state.mu.Lock()
			state.workerPid = nil
			state.stoppedAt = time.Now().UnixMilli()
			state.mu.Unlock()
			state.writeState()
			supervisorLog("守护进程已退出")
			os.Exit(0)
		}
		if proc == nil || proc.Process == nil {
			finish()
			return
		}
		if runtime.GOOS == "windows" {
			_ = proc.Process.Kill()
		} else {
			_ = proc.Process.Signal(os.Interrupt)
		}
		select {
		case <-doneCh:
			finish()
		case <-time.After(6 * time.Second):
			supervisorLog("工作进程未在 6s 内退出，发送 SIGKILL")
			_ = proc.Process.Kill()
			time.Sleep(800 * time.Millisecond)
			finish()
		}
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		for sig := range sigCh {
			shutdown(strings.ToUpper(sig.String()))
			return
		}
	}()

	state.writeState()
	supervisorLog(fmt.Sprintf("守护进程已启动（PID %d），工作目录数据：%s", os.Getpid(), dataDir))
	spawnWorker("首次启动")
	healthTicker = time.NewTicker(time.Duration(intervalMs) * time.Millisecond)
	go func() {
		for {
			select {
			case <-healthStop:
				return
			case <-healthTicker.C:
				healthLoop()
			}
		}
	}()
	select {}
}
