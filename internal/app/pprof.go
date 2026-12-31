package app

import (
	"fmt"
	"net/http"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"
)

// servePprof serves a small stdlib-only subset of /debug/pprof profiles (gated by observability.pprofEnabled + admin auth).
func servePprof(w http.ResponseWriter, r *http.Request, pathname string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		sendJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return
	}
	if pathname == "/debug/pprof" || pathname == "/debug/pprof/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><meta charset="utf-8"><title>Airu pprof</title></head><body><h1>Airu pprof</h1><ul>
<li><a href="/debug/pprof/goroutine?debug=1">goroutine (debug=1)</a></li>
<li><a href="/debug/pprof/heap?debug=1">heap (debug=1)</a></li>
<li><a href="/debug/pprof/allocs?debug=1">allocs</a></li>
<li><a href="/debug/pprof/block?debug=1">block</a></li>
<li><a href="/debug/pprof/mutex?debug=1">mutex</a></li>
<li><a href="/debug/pprof/threadcreate?debug=1">threadcreate</a></li>
<li><a href="/debug/pprof/profile?seconds=10">CPU profile (seconds=10)</a></li>
</ul><p>Requires admin/superuser session.</p></body></html>`)
		return
	}
	if pathname == "/debug/pprof/cmdline" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "airu")
		return
	}
	if pathname == "/debug/pprof/profile" {
		sec := 30
		if v, err := strconv.Atoi(r.URL.Query().Get("seconds")); err == nil && v >= 1 && v <= 60 {
			sec = v
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename=cpu.pprof")
		if err := pprof.StartCPUProfile(w); err != nil {
			sendJSON(w, 500, map[string]any{"ok": false, "error": "启动 CPU profile 失败：" + err.Error()})
			return
		}
		defer pprof.StopCPUProfile()
		select {
		case <-time.After(time.Duration(sec) * time.Second):
		case <-r.Context().Done():
		}
		return
	}
	name := strings.TrimPrefix(pathname, "/debug/pprof/")
	if strings.Contains(name, "/") || name == "" {
		sendJSON(w, 404, map[string]any{"ok": false, "error": "unknown pprof profile"})
		return
	}
	if name == "goroutine" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		_, _ = w.Write(buf[:n])
		return
	}
	p := pprof.Lookup(name)
	if p == nil {
		sendJSON(w, 404, map[string]any{"ok": false, "error": "unknown pprof profile: " + name})
		return
	}
	debugMode := 0
	if v, err := strconv.Atoi(r.URL.Query().Get("debug")); err == nil && v >= 0 && v <= 2 {
		debugMode = v
	}
	if debugMode > 0 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	_ = p.WriteTo(w, debugMode)
}
