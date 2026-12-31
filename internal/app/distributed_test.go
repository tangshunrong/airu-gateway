package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// startKVREDIS implements RESP commands needed by distributed rate limiting/budgets/cache: GET/SET/INCRBY/INCRBYFLOAT/DEL.
func startKVREDIS(t *testing.T) (string, *map[string]string, *sync.Mutex, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	store := map[string]string{}
	var mu sync.Mutex
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					args, err := readFakeRESP(br)
					if err != nil {
						return
					}
					if len(args) == 0 {
						continue
					}
					cmd := strings.ToUpper(args[0])
					mu.Lock()
					switch cmd {
					case "GET":
						v, ok := store[args[1]]
						mu.Unlock()
						if !ok {
							_, _ = io.WriteString(c, "$-1\r\n")
						} else {
							_, _ = fmt.Fprintf(c, "$%d\r\n%s\r\n", len(v), v)
						}
					case "SET":
						key, val := args[1], args[2]
						nx := false
						for _, a := range args[3:] {
							if strings.EqualFold(a, "NX") {
								nx = true
							}
						}
						if nx {
							if _, exists := store[key]; exists {
								mu.Unlock()
								_, _ = io.WriteString(c, "$-1\r\n")
								continue
							}
						}
						store[key] = val
						mu.Unlock()
						_, _ = io.WriteString(c, "+OK\r\n")
					case "INCRBY":
						key := args[1]
						delta, _ := strconv.ParseInt(args[2], 10, 64)
						cur, _ := strconv.ParseInt(store[key], 10, 64)
						cur += delta
						store[key] = strconv.FormatInt(cur, 10)
						mu.Unlock()
						_, _ = fmt.Fprintf(c, ":%d\r\n", cur)
					case "INCRBYFLOAT":
						key := args[1]
						delta, _ := strconv.ParseFloat(args[2], 64)
						cur, _ := strconv.ParseFloat(store[key], 64)
						cur += delta
						store[key] = strconv.FormatFloat(cur, 'f', -1, 64)
						mu.Unlock()
						_, _ = fmt.Fprintf(c, "+%s\r\n", store[key])
					case "DEL":
						n := 0
						for _, k := range args[1:] {
							if _, ok := store[k]; ok {
								delete(store, k)
								n++
							}
						}
						mu.Unlock()
						_, _ = fmt.Fprintf(c, ":%d\r\n", n)
					default:
						mu.Unlock()
						_, _ = io.WriteString(c, "+OK\r\n")
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), &store, &mu, func() { _ = ln.Close() }
}

func TestDistributedGlobalRateLimitAcrossReplicas(t *testing.T) {
	addr, _, _, closeRedis := startKVREDIS(t)
	defer closeRedis()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	mkRaw := func() map[string]any {
		return map[string]any{
			"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
			"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
			"rateLimit": map[string]any{"enabled": true, "rpmGlobal": 2, "windowMs": 60000},
			"distributed": map[string]any{
				"enabled": true, "backend": "redis", "redisAddr": addr, "keyPrefix": "airu:dist-rl:", "failOpen": false,
			},
		}
	}
	_, base1, cleanup1 := startFeatureGateway(t, mkRaw(), Options{AuthDisabled: true})
	defer cleanup1()
	_, base2, cleanup2 := startFeatureGateway(t, mkRaw(), Options{AuthDisabled: true})
	defer cleanup2()
	post := func(base string) (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st, string(b)
	}
	if st, b := post(base1); st != 200 {
		t.Fatalf("gateway1 first request: %d %s", st, b)
	}
	if st, b := post(base2); st != 200 {
		t.Fatalf("gateway2 second request (shared count=2): %d %s", st, b)
	}
	if st, b := post(base1); st != 429 || !strings.Contains(b, "rate_limit_global_rpm_exceeded") {
		t.Fatalf("third request across replicas should be 429 rpmGlobal: %d %s", st, b)
	}
}

func TestDistributedFailClosedAndFailOpen(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	mk := func(failOpen bool) map[string]any {
		return map[string]any{
			"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
			"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
			"rateLimit": map[string]any{"enabled": true, "rpmGlobal": 10},
			"distributed": map[string]any{
				"enabled": true, "backend": "redis", "redisAddr": "127.0.0.1:1", "failOpen": failOpen, "timeoutMs": 200,
			},
		}
	}
	post := func(base string) (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st, string(b)
	}
	_, baseClosed, cleanup1 := startFeatureGateway(t, mk(false), Options{AuthDisabled: true})
	defer cleanup1()
	if st, b := post(baseClosed); st != 503 || !strings.Contains(b, "distributed_unavailable") {
		t.Fatalf("fail-closed should return 503 distributed_unavailable: %d %s", st, b)
	}
	_, baseOpen, cleanup2 := startFeatureGateway(t, mk(true), Options{AuthDisabled: true})
	defer cleanup2()
	if st, b := post(baseOpen); st != 200 {
		t.Fatalf("fail-open should allow request: %d %s", st, b)
	}
}

func TestDistributedSharedSpendBudgets(t *testing.T) {
	addr, _, _, closeRedis := startKVREDIS(t)
	defer closeRedis()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200)) // prompt 3, completion 2
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "inputPricePer1M": 1000, "outputPricePer1M": 2000}},
		"apiKeys":   map[string]any{"requireForInference": true},
		"teams":     []any{map[string]any{"name": "team-a", "org": "acme"}},
		"organizations": []any{
			map[string]any{"name": "acme"},
		},
		"distributed": map[string]any{"enabled": true, "backend": "redis", "redisAddr": addr, "keyPrefix": "airu:dist-budget:", "failOpen": false},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", authH, map[string]any{
		"name": "budget-key", "team": "team-a", "rateLimit": map[string]any{"budgetUsd": 10},
	})
	if st != 200 {
		t.Fatalf("create key: %d %s", st, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	rec := out["record"].(map[string]any)
	keyID := rec["id"].(string)
	if rec["org"] != "acme" {
		t.Fatalf("org should be derived from team: %+v", rec)
	}
	secret := out["key"].(string)
	// Shared Redis already shows $20 spent (e.g. by another replica) -> budget exceeded locally untouched.
	ds, err := NewDistributedStore(config.DistributedConfig{Enabled: true, Backend: "redis", RedisAddr: addr, KeyPrefix: "airu:dist-budget:", FailOpen: false, TimeoutMs: 1000, LeaseTtlSec: 3600})
	if err != nil {
		t.Fatal(err)
	}
	defer ds.Close()
	if err := ds.AddSpend(keyID, "team-a", "acme", 20, time.Now().UnixMilli()); err != nil {
		t.Fatalf("seed spend: %v", err)
	}
	snap, err := ds.Spend(keyID, "team-a", "acme", time.Now().UnixMilli())
	if err != nil || snap.KeyTotal < 20 || snap.TeamDaily < 20 || snap.OrgDaily < 20 {
		t.Fatalf("spend snapshot wrong: %+v err=%v", snap, err)
	}
	chat := func() (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + secret},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st, string(b)
	}
	if st, b := chat(); st != 429 || !strings.Contains(b, "budget_exceeded") {
		t.Fatalf("distributed spend should block budget: %d %s", st, b)
	}
}
