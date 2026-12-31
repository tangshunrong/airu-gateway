package app

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// fakeFullRedis implements the RESP commands used by the distributed/shared-state features.
type fakeFullRedis struct {
	mu         sync.Mutex
	kv         map[string]string
	hashes     map[string]map[string]string
	lists      map[string][]string
	sets       map[string]map[string]bool
	movedTo    string
	masterAddr string
}

func startFullFakeRedis(t *testing.T, tlsCfg *tls.Config) (*fakeFullRedis, string) {
	t.Helper()
	var ln net.Listener
	var err error
	if tlsCfg != nil {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatalf("listen fake redis: %v", err)
	}
	f := &fakeFullRedis{kv: map[string]string{}, hashes: map[string]map[string]string{}, lists: map[string][]string{}, sets: map[string]map[string]bool{}}
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return f, ln.Addr().String()
}

func (f *fakeFullRedis) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	writeBulk := func(s string) { _, _ = fmt.Fprintf(c, "$%d\r\n%s\r\n", len(s), s) }
	writeArray := func(items []string) {
		_, _ = fmt.Fprintf(c, "*%d\r\n", len(items))
		for _, it := range items {
			writeBulk(it)
		}
	}
	for {
		args, err := readFakeRESP(br)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])
		f.mu.Lock()
		if f.movedTo != "" && cmd != "PING" && cmd != "AUTH" && cmd != "SELECT" && cmd != "ASKING" && cmd != "SENTINEL" {
			target := f.movedTo
			f.mu.Unlock()
			_, _ = io.WriteString(c, "-MOVED 3999 "+target+"\r\n")
			continue
		}
		switch cmd {
		case "SENTINEL":
			master := f.masterAddr
			f.mu.Unlock()
			if master == "" {
				_, _ = io.WriteString(c, "*-1\r\n")
				continue
			}
			host, port, _ := net.SplitHostPort(master)
			writeArray([]string{host, port})
		case "GET":
			v, ok := f.kv[args[1]]
			f.mu.Unlock()
			if !ok {
				_, _ = io.WriteString(c, "$-1\r\n")
			} else {
				writeBulk(v)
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
				if _, exists := f.kv[key]; exists {
					f.mu.Unlock()
					_, _ = io.WriteString(c, "$-1\r\n")
					continue
				}
			}
			f.kv[key] = val
			f.mu.Unlock()
			_, _ = io.WriteString(c, "+OK\r\n")
		case "INCRBY":
			delta, _ := strconv.ParseInt(args[2], 10, 64)
			cur, _ := strconv.ParseInt(f.kv[args[1]], 10, 64)
			cur += delta
			f.kv[args[1]] = strconv.FormatInt(cur, 10)
			f.mu.Unlock()
			_, _ = fmt.Fprintf(c, ":%d\r\n", cur)
		case "INCRBYFLOAT":
			delta, _ := strconv.ParseFloat(args[2], 64)
			cur, _ := strconv.ParseFloat(f.kv[args[1]], 64)
			cur += delta
			f.kv[args[1]] = strconv.FormatFloat(cur, 'f', -1, 64)
			f.mu.Unlock()
			_, _ = fmt.Fprintf(c, "+%s\r\n", f.kv[args[1]])
		case "DEL":
			n := 0
			for _, k := range args[1:] {
				if _, ok := f.kv[k]; ok {
					delete(f.kv, k)
					n++
				}
				if _, ok := f.hashes[k]; ok {
					delete(f.hashes, k)
					n++
				}
				if _, ok := f.lists[k]; ok {
					delete(f.lists, k)
					n++
				}
				if _, ok := f.sets[k]; ok {
					delete(f.sets, k)
					n++
				}
			}
			f.mu.Unlock()
			_, _ = fmt.Fprintf(c, ":%d\r\n", n)
		case "EXPIRE", "PEXPIRE":
			f.mu.Unlock()
			_, _ = io.WriteString(c, ":1\r\n")
		case "HSET":
			h := f.hashes[args[1]]
			if h == nil {
				h = map[string]string{}
				f.hashes[args[1]] = h
			}
			for i := 2; i+1 < len(args); i += 2 {
				h[args[i]] = args[i+1]
			}
			f.mu.Unlock()
			_, _ = io.WriteString(c, ":1\r\n")
		case "HGET":
			v, ok := f.hashes[args[1]][args[2]]
			f.mu.Unlock()
			if !ok {
				_, _ = io.WriteString(c, "$-1\r\n")
			} else {
				writeBulk(v)
			}
		case "HGETALL":
			h := f.hashes[args[1]]
			items := make([]string, 0, len(h)*2)
			for k, v := range h {
				items = append(items, k, v)
			}
			f.mu.Unlock()
			writeArray(items)
		case "HINCRBY":
			h := f.hashes[args[1]]
			if h == nil {
				h = map[string]string{}
				f.hashes[args[1]] = h
			}
			delta, _ := strconv.ParseInt(args[3], 10, 64)
			cur, _ := strconv.ParseInt(h[args[2]], 10, 64)
			cur += delta
			h[args[2]] = strconv.FormatInt(cur, 10)
			f.mu.Unlock()
			_, _ = fmt.Fprintf(c, ":%d\r\n", cur)
		case "HINCRBYFLOAT":
			h := f.hashes[args[1]]
			if h == nil {
				h = map[string]string{}
				f.hashes[args[1]] = h
			}
			delta, _ := strconv.ParseFloat(args[3], 64)
			cur, _ := strconv.ParseFloat(h[args[2]], 64)
			cur += delta
			h[args[2]] = strconv.FormatFloat(cur, 'f', -1, 64)
			f.mu.Unlock()
			_, _ = fmt.Fprintf(c, "+%s\r\n", h[args[2]])
		case "RPUSH":
			f.lists[args[1]] = append(f.lists[args[1]], args[2:]...)
			n := len(f.lists[args[1]])
			f.mu.Unlock()
			_, _ = fmt.Fprintf(c, ":%d\r\n", n)
		case "LRANGE":
			l := f.lists[args[1]]
			start, _ := strconv.Atoi(args[2])
			stop, _ := strconv.Atoi(args[3])
			if start < 0 {
				start = len(l) + start
			}
			if stop < 0 {
				stop = len(l) + stop
			}
			if start < 0 {
				start = 0
			}
			if stop >= len(l) {
				stop = len(l) - 1
			}
			items := []string{}
			if start <= stop && start < len(l) {
				items = append(items, l[start:stop+1]...)
			}
			f.mu.Unlock()
			writeArray(items)
		case "LTRIM":
			l := f.lists[args[1]]
			start, _ := strconv.Atoi(args[2])
			stop, _ := strconv.Atoi(args[3])
			if start < 0 {
				start = len(l) + start
			}
			if stop < 0 {
				stop = len(l) + stop
			}
			if start < 0 {
				start = 0
			}
			if stop >= len(l) {
				stop = len(l) - 1
			}
			if start > stop || start >= len(l) {
				f.lists[args[1]] = nil
			} else {
				f.lists[args[1]] = append([]string(nil), l[start:stop+1]...)
			}
			f.mu.Unlock()
			_, _ = io.WriteString(c, "+OK\r\n")
		case "SADD":
			set := f.sets[args[1]]
			if set == nil {
				set = map[string]bool{}
				f.sets[args[1]] = set
			}
			for _, m := range args[2:] {
				set[m] = true
			}
			f.mu.Unlock()
			_, _ = io.WriteString(c, ":1\r\n")
		case "SREM":
			set := f.sets[args[1]]
			for _, m := range args[2:] {
				delete(set, m)
			}
			f.mu.Unlock()
			_, _ = io.WriteString(c, ":1\r\n")
		case "SMEMBERS":
			set := f.sets[args[1]]
			items := make([]string, 0, len(set))
			for m := range set {
				items = append(items, m)
			}
			f.mu.Unlock()
			writeArray(items)
		default:
			f.mu.Unlock()
			_, _ = io.WriteString(c, "+OK\r\n")
		}
	}
}

func TestRedisClientTLSSentinelCluster(t *testing.T) {
	// 1) TLS with custom CA
	caPEM, _, caCert, caKey := p1MakeCert(t, "redis-test-ca", nil, nil, true, nil, nil, nil)
	srvPEM, srvKeyPEM, _, _ := p1MakeCert(t, "redis", caCert, caKey, false, []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	cert, err := tls.X509KeyPair(srvPEM, srvKeyPEM)
	if err != nil {
		t.Fatalf("redis tls keypair: %v", err)
	}
	tlsFake, tlsAddr := startFullFakeRedis(t, &tls.Config{Certificates: []tls.Certificate{cert}})
	caPath := filepath.Join(t.TempDir(), "redis-ca.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	dsTLS, err := NewDistributedStore(config.DistributedConfig{
		Enabled: true, Backend: "redis", RedisAddr: tlsAddr, RedisTLS: true, RedisTLSCAFile: caPath,
		RedisTLSServerName: "localhost", TimeoutMs: 1000, LeaseTtlSec: 60,
	})
	if err != nil {
		t.Fatalf("tls store: %v", err)
	}
	defer dsTLS.Close()
	if _, err := dsTLS.AddInt(dsTLS.Key("tls", "k"), 3, 0); err != nil {
		t.Fatalf("tls redis AddInt: %v", err)
	}
	if v, err := dsTLS.GetInt(dsTLS.Key("tls", "k")); err != nil || v != 3 {
		t.Fatalf("tls redis GetInt = %d err=%v", v, err)
	}
	tlsFake.mu.Lock()
	if tlsFake.kv["ttl:k"] != "3" && len(tlsFake.kv) == 0 {
		t.Fatalf("tls fake redis did not receive write")
	}
	tlsFake.mu.Unlock()

	// 2) Sentinel discovery of master
	masterFake, masterAddr := startFullFakeRedis(t, nil)
	sentinelFake, sentinelAddr := startFullFakeRedis(t, nil)
	sentinelFake.mu.Lock()
	sentinelFake.masterAddr = masterAddr
	sentinelFake.mu.Unlock()
	dsSentinel, err := NewDistributedStore(config.DistributedConfig{
		Enabled: true, Backend: "redis", RedisSentinelAddrs: []string{sentinelAddr}, RedisMasterName: "mymaster", TimeoutMs: 1000, LeaseTtlSec: 60,
	})
	if err != nil {
		t.Fatalf("sentinel store: %v", err)
	}
	defer dsSentinel.Close()
	if _, err := dsSentinel.AddInt(dsSentinel.Key("sentinel", "k"), 7, 0); err != nil {
		t.Fatalf("sentinel AddInt: %v", err)
	}
	masterFake.mu.Lock()
	got := masterFake.kv[dsSentinel.Key("sentinel", "k")]
	masterFake.mu.Unlock()
	if got != "7" {
		t.Fatalf("sentinel master did not receive write, got %q", got)
	}

	// 3) Redis Cluster MOVED redirect
	targetFake, targetAddr := startFullFakeRedis(t, nil)
	sourceFake, sourceAddr := startFullFakeRedis(t, nil)
	sourceFake.mu.Lock()
	sourceFake.movedTo = targetAddr
	sourceFake.mu.Unlock()
	dsCluster, err := NewDistributedStore(config.DistributedConfig{
		Enabled: true, Backend: "redis", RedisCluster: true, RedisAddrs: []string{sourceAddr}, TimeoutMs: 1000, LeaseTtlSec: 60,
	})
	if err != nil {
		t.Fatalf("cluster store: %v", err)
	}
	defer dsCluster.Close()
	if _, err := dsCluster.AddInt(dsCluster.Key("cluster", "k"), 5, 0); err != nil {
		t.Fatalf("cluster AddInt: %v", err)
	}
	targetFake.mu.Lock()
	got = targetFake.kv[dsCluster.Key("cluster", "k")]
	targetFake.mu.Unlock()
	if got != "5" {
		t.Fatalf("cluster redirect target did not receive write, got %q", got)
	}
}

func TestLeaderElectionAndSharedMetadata(t *testing.T) {
	_, addr := startFullFakeRedis(t, nil)
	ds, err := NewDistributedStore(config.DistributedConfig{Enabled: true, Backend: "redis", RedisAddr: addr, KeyPrefix: "ha1:", TimeoutMs: 1000, LeaseTtlSec: 60})
	if err != nil {
		t.Fatal(err)
	}
	defer ds.Close()

	// Leader election: only one leader; release allows takeover.
	l1 := NewLeaderElector(ds, "cluster", "node-a", 5)
	l2 := NewLeaderElector(ds, "cluster", "node-b", 5)
	l1.tick()
	if !l1.IsLeader() || l1.Status()["leader"] != true {
		t.Fatalf("l1 should be leader: %+v", l1.Status())
	}
	l2.tick()
	if l2.IsLeader() {
		t.Fatalf("l2 must not become leader while l1 holds lease")
	}
	l1.tick() // renew
	if !l1.IsLeader() {
		t.Fatal("l1 renew failed")
	}
	l1.Release()
	l2.tick()
	if !l2.IsLeader() {
		t.Fatalf("l2 should become leader after release: %+v", l2.Status())
	}

	// Shared usage ledger across two independent ledger instances.
	lA := NewUsageLedger("")
	lB := NewUsageLedger("")
	lA.SetDistributed(ds)
	lB.SetDistributed(ds)
	now := time.Now().UnixMilli()
	lA.Add(UsageLedgerRecord{Time: now, KeyID: "key_x", KeyName: "X", Team: "team-a", Org: "acme", Model: "m1", Requests: 1, PromptTokens: 100, CompletionTokens: 50, CostUsd: 0.25, Breakdown: costBreakdown{InputCost: 0.15, TotalCost: 0.25}})
	entries := lB.MonthEntries(time.Now().Format("2006-01"), "acme", "")
	if len(entries) != 1 || entries[0].Requests != 1 || entries[0].PromptTokens != 100 || entries[0].CompletionTokens != 50 {
		t.Fatalf("shared ledger MonthEntries wrong: %+v", entries)
	}
	if entries[0].CostUsd < 0.249 || entries[0].CostUsd > 0.251 {
		t.Fatalf("shared ledger cost wrong: %+v", entries[0].CostUsd)
	}
	series := lB.UsageSeries(now-3600*1000, now+3600*1000, "hour", "acme", "", "m1", "key_x")
	if len(series) != 1 || series[0].Requests != 1 {
		t.Fatalf("shared ledger hourly series wrong: %+v", series)
	}
	daySeries := lB.UsageSeries(now-24*3600*1000, now+3600*1000, "day", "acme", "", "", "")
	if len(daySeries) != 1 || daySeries[0].Requests != 1 {
		t.Fatalf("shared ledger day series wrong: %+v", daySeries)
	}
	if months := lB.Months(); len(months) == 0 || months[len(months)-1] != time.Now().Format("2006-01") {
		t.Fatalf("shared ledger Months wrong: %+v", months)
	}

	// Shared API key usage stats.
	storeA := NewAPIKeyStore("")
	storeB := NewAPIKeyStore("")
	storeA.SetDistributed(ds)
	storeB.SetDistributed(ds)
	rec, _, err := storeA.CreateWithOptions(APIKeyCreateOptions{Name: "k1", Team: "team-a", Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	exp, _ := storeA.ExportStored()
	if err := storeB.ReplaceFromJSON(exp); err != nil {
		t.Fatal(err)
	}
	storeA.RecordUsageDetail(rec.ID, 100, 50, 0.5, true)
	gotRec, ok := storeB.Get(rec.ID)
	if !ok || gotRec.Requests != 1 || gotRec.PromptTokens != 100 || gotRec.CompletionTokens != 50 || gotRec.Tokens != 150 || gotRec.CostUsd < 0.49 {
		t.Fatalf("shared API key stats from B wrong: %+v", gotRec)
	}
	storeB.RecordUsageDetail(rec.ID, 10, 5, 0.05, false)
	gotA, _ := storeA.Get(rec.ID)
	if gotA.Requests != 2 || gotA.PromptTokens != 110 || gotA.Errors != 1 {
		t.Fatalf("shared API key stats merged on A wrong: %+v", gotA)
	}

	// Shared session metadata across two replicas.
	amA := NewAuthManager(Options{})
	amB := NewAuthManager(Options{})
	amA.SetSharedStore(ds)
	amB.SetSharedStore(ds)
	res := amA.Login(DefaultAdminUser, DefaultAdminPassword)
	if res == nil {
		t.Fatal("login failed")
	}
	authReq := func(token string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	req := authReq(res.Token)
	if id := amB.Authenticate(req); !id.Authenticated || id.Username != DefaultAdminUser {
		t.Fatalf("session from replica A not accepted on B: %+v", id)
	}
	sessions := amB.ListSessions(AuthIdentity{Username: DefaultAdminUser, Token: res.Token})
	if len(sessions) != 1 || sessions[0]["current"] != true {
		t.Fatalf("shared ListSessions wrong: %+v", sessions)
	}
	idB := amB.Authenticate(req)
	jti, _ := sessions[0]["id"].(string)
	if rev, ok := amB.RevokeSession(idB, jti, false); !ok || !rev.Current {
		t.Fatalf("shared RevokeSession failed: %+v", rev)
	}
	if id := amA.Authenticate(req); id.Authenticated {
		t.Fatalf("session should be invalid on A after revocation on B: %+v", id)
	}

	// Shared audit log with continuous global hash chain.
	audA := NewAuditLogger("", 1000, 1)
	audB := NewAuditLogger("", 1000, 1)
	audA.SetDistributed(ds)
	audB.SetDistributed(ds)
	audA.AddOrg("alice", "admin", "acme", "10.0.0.1", "login", "alice", "", true)
	audB.AddOrg("bob", "admin", "beta", "10.0.0.2", "config_update", "config", "", true)
	audA.AddOrg("alice", "admin", "acme", "10.0.0.1", "cache_invalidate", "m", "", true)
	all, total := audB.QueryFilter(50, "", "", 0, 0, "")
	if total != 3 || len(all) != 3 {
		t.Fatalf("shared audit query on B wrong: total=%d len=%d", total, len(all))
	}
	acme, acmeTotal := audB.QueryFilter(50, "", "", 0, 0, "acme")
	if acmeTotal != 2 || len(acme) != 2 {
		t.Fatalf("shared audit org filter wrong: total=%d len=%d", acmeTotal, len(acme))
	}
	if ok, count, msg := audA.Verify(); !ok || count != 3 {
		t.Fatalf("shared audit verify failed: ok=%v count=%d msg=%s", ok, count, msg)
	}
}
