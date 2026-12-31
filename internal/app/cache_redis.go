package app

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// redisClientOptions configures standalone, Sentinel, or Cluster RESP access with optional TLS.
type redisClientOptions struct {
	Addrs         []string
	Password      string
	DB            int
	Cluster       bool
	SentinelAddrs []string
	MasterName    string
	TLSConfig     *tls.Config
	Timeout       time.Duration
}

func buildRedisTLSConfig(enabled, skipVerify bool, caFile, serverName string) (*tls.Config, error) {
	if !enabled {
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: skipVerify, ServerName: strings.TrimSpace(serverName)}
	if strings.TrimSpace(caFile) != "" {
		pem, err := os.ReadFile(strings.TrimSpace(caFile))
		if err != nil {
			return nil, fmt.Errorf("读取 Redis TLS CA 文件失败：%w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("Redis TLS CA 文件不含有效 PEM 证书")
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

func dedupeAddrs(primary string, extra []string) []string {
	out := make([]string, 0, len(extra)+1)
	seen := map[string]bool{}
	add := func(a string) {
		a = strings.TrimSpace(a)
		if a == "" || seen[a] {
			return
		}
		seen[a] = true
		out = append(out, a)
	}
	add(primary)
	for _, a := range extra {
		add(a)
	}
	return out
}

func redisOptionsFromDistributed(cfg config.DistributedConfig) (redisClientOptions, error) {
	tlsCfg, err := buildRedisTLSConfig(cfg.RedisTLS, cfg.RedisTLSSkipVerify, cfg.RedisTLSCAFile, cfg.RedisTLSServerName)
	if err != nil {
		return redisClientOptions{}, err
	}
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout < 100*time.Millisecond {
		timeout = 1500 * time.Millisecond
	}
	return redisClientOptions{
		Addrs: dedupeAddrs(cfg.RedisAddr, cfg.RedisAddrs), Password: cfg.RedisPassword, DB: int(cfg.RedisDB),
		Cluster: cfg.RedisCluster, SentinelAddrs: dedupeAddrs("", cfg.RedisSentinelAddrs), MasterName: strings.TrimSpace(cfg.RedisMasterName),
		TLSConfig: tlsCfg, Timeout: timeout,
	}, nil
}

func redisOptionsFromCache(cfg config.CacheConfig) (redisClientOptions, error) {
	tlsCfg, err := buildRedisTLSConfig(cfg.RedisTLS, cfg.RedisTLSSkipVerify, cfg.RedisTLSCAFile, cfg.RedisTLSServerName)
	if err != nil {
		return redisClientOptions{}, err
	}
	return redisClientOptions{
		Addrs: dedupeAddrs(cfg.RedisAddr, cfg.RedisAddrs), Password: cfg.RedisPassword, DB: int(cfg.RedisDB),
		Cluster: cfg.RedisCluster, SentinelAddrs: dedupeAddrs("", cfg.RedisSentinelAddrs), MasterName: strings.TrimSpace(cfg.RedisMasterName),
		TLSConfig: tlsCfg, Timeout: 1500 * time.Millisecond,
	}, nil
}

// redisCacheClient is a tiny RESP2 client using only the standard library.
// It supports standalone/Cluster (MOVED/ASK redirects), Sentinel master discovery, TLS, and pooled connections.
type redisCacheClient struct {
	opts redisClientOptions

	mu     sync.Mutex
	closed bool
	pools  map[string]chan net.Conn
	rr     atomic.Uint64

	masterMu   sync.Mutex
	masterAddr string
	masterAt   time.Time
	stale      bool
}

func newRedisCacheClient(addr, password string, db int) *redisCacheClient {
	return newRedisClient(redisClientOptions{Addrs: []string{strings.TrimSpace(addr)}, Password: password, DB: db, Timeout: 1500 * time.Millisecond})
}

func newRedisClient(opts redisClientOptions) *redisCacheClient {
	if opts.Timeout <= 0 {
		opts.Timeout = 1500 * time.Millisecond
	}
	return &redisCacheClient{opts: opts, pools: map[string]chan net.Conn{}}
}

func (r *redisCacheClient) poolFor(addr string) chan net.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	p := r.pools[addr]
	if p == nil {
		p = make(chan net.Conn, 4)
		r.pools[addr] = p
	}
	return p
}

func (r *redisCacheClient) dialRaw(addr string, selectDB bool) (net.Conn, error) {
	return r.dialRawWithPassword(addr, selectDB, r.opts.Password)
}

func (r *redisCacheClient) dialRawWithPassword(addr string, selectDB bool, password string) (net.Conn, error) {
	timeout := r.opts.Timeout
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if r.opts.TLSConfig != nil {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, r.opts.TLSConfig.Clone())
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	br := bufio.NewReader(conn)
	if password != "" {
		if err := redisWriteCommand(conn, "AUTH", password); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if _, err := redisReadReply(br); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	if selectDB && r.opts.DB != 0 && !r.opts.Cluster {
		if err := redisWriteCommand(conn, "SELECT", strconv.Itoa(r.opts.DB)); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if _, err := redisReadReply(br); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufferedRedisConn{Conn: conn, br: br}, nil
}

type bufferedRedisConn struct {
	net.Conn
	br *bufio.Reader
}

func (r *redisCacheClient) acquire(addr string) (net.Conn, error) {
	p := r.poolFor(addr)
	if p == nil {
		return nil, errors.New("redis closed")
	}
	select {
	case conn := <-p:
		return conn, nil
	default:
	}
	conn, err := r.dialRaw(addr, true)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

func (r *redisCacheClient) release(addr string, conn net.Conn, healthy bool) {
	if conn == nil {
		return
	}
	if !healthy {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	p := r.poolFor(addr)
	if p == nil {
		_ = conn.Close()
		return
	}
	select {
	case p <- conn:
	default:
		_ = conn.Close()
	}
}

func redisWriteCommand(w io.Writer, args ...string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// redisReadAny parses a RESP2 reply: simple/int/bulk => []byte (nil for null bulk), array => []any.
func redisReadAny(br *bufio.Reader) (any, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if len(line) == 0 {
		return nil, errors.New("empty redis reply")
	}
	switch line[0] {
	case '+', ':':
		return []byte(line[1:]), nil
	case '-':
		return nil, errors.New("redis error: " + line[1:])
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return []byte(nil), nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		return buf[:n], nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return []any(nil), nil
		}
		arr := make([]any, n)
		for i := 0; i < n; i++ {
			v, err := redisReadAny(br)
			if err != nil {
				return nil, err
			}
			arr[i] = v
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("unsupported redis reply: %q", line[:1])
	}
}

func redisReadReply(br *bufio.Reader) ([]byte, error) {
	v, err := redisReadAny(br)
	if err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case []byte:
		return x, nil
	case []any:
		return nil, errors.New("unexpected redis array reply")
	default:
		return nil, errors.New("unsupported redis reply type")
	}
}

func redisReadArray(br *bufio.Reader) ([][]byte, error) {
	v, err := redisReadAny(br)
	if err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case nil:
		return nil, nil
	case []any:
		out := make([][]byte, 0, len(x))
		for _, it := range x {
			switch e := it.(type) {
			case nil:
				out = append(out, nil)
			case []byte:
				out = append(out, e)
			case []any:
				// Flatten nested arrays (e.g. Sentinel variants) to their string fields.
				for _, sub := range e {
					if b, ok := sub.([]byte); ok {
						out = append(out, b)
					}
				}
			default:
				out = append(out, []byte(fmt.Sprint(e)))
			}
		}
		return out, nil
	case []byte:
		if x == nil {
			return nil, nil
		}
		return [][]byte{x}, nil
	default:
		return nil, errors.New("unexpected redis reply type")
	}
}

func (r *redisCacheClient) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *redisCacheClient) resolveMaster() (string, error) {
	r.masterMu.Lock()
	if r.masterAddr != "" && !r.stale && time.Since(r.masterAt) < 5*time.Second {
		addr := r.masterAddr
		r.masterMu.Unlock()
		return addr, nil
	}
	r.masterMu.Unlock()
	if r.opts.MasterName == "" || len(r.opts.SentinelAddrs) == 0 {
		return "", errors.New("redis Sentinel 未配置 masterName/redisSentinelAddrs")
	}
	var lastErr error
	for _, saddr := range r.opts.SentinelAddrs {
		conn, err := r.dialRaw(saddr, false)
		if err != nil && r.opts.Password != "" {
			// Sentinel may not require auth even when the Redis master does.
			conn, err = r.dialRawWithPassword(saddr, false, "")
		}
		if err != nil {
			lastErr = err
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(r.opts.Timeout))
		err = redisWriteCommand(conn, "SENTINEL", "get-master-addr-by-name", r.opts.MasterName)
		var arr [][]byte
		if err == nil {
			br := bufio.NewReader(conn)
			if bc, ok := conn.(*bufferedRedisConn); ok {
				br = bc.br
			}
			arr, err = redisReadArray(br)
		}
		_ = conn.Close()
		if err != nil || len(arr) < 2 {
			if err == nil {
				err = errors.New("Sentinel 返回的 master 地址无效")
			}
			lastErr = err
			continue
		}
		host := strings.TrimSpace(string(arr[0]))
		port := strings.TrimSpace(string(arr[1]))
		if host == "" || port == "" {
			lastErr = errors.New("Sentinel 返回空 master 地址")
			continue
		}
		addr := net.JoinHostPort(host, port)
		r.masterMu.Lock()
		r.masterAddr = addr
		r.masterAt = time.Now()
		r.stale = false
		r.masterMu.Unlock()
		return addr, nil
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的 Redis Sentinel 节点")
	}
	return "", lastErr
}

func (r *redisCacheClient) invalidateMaster() {
	r.masterMu.Lock()
	r.stale = true
	r.masterAddr = ""
	r.masterMu.Unlock()
}

func parseRedisRedirect(err error) (addr string, ask bool, ok bool) {
	if err == nil {
		return "", false, false
	}
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "redis error: ")
	var rest string
	switch {
	case strings.HasPrefix(msg, "MOVED "):
		rest = strings.TrimPrefix(msg, "MOVED ")
	case strings.HasPrefix(msg, "ASK "):
		rest = strings.TrimPrefix(msg, "ASK ")
		ask = true
	default:
		return "", false, false
	}
	parts := strings.Fields(rest)
	if len(parts) < 2 {
		return "", false, false
	}
	return parts[1], ask, true
}

// execOn runs one command on addr, following Cluster MOVED/ASK redirects (up to 4 hops).
func (r *redisCacheClient) execOn(addr string, args []string, wantArray bool) ([]byte, [][]byte, error) {
	ask := false
	for hop := 0; hop < 5; hop++ {
		conn, err := r.acquire(addr)
		if err != nil {
			return nil, nil, err
		}
		_ = conn.SetDeadline(time.Now().Add(r.opts.Timeout))
		br := bufio.NewReader(conn)
		if bc, ok := conn.(*bufferedRedisConn); ok {
			br = bc.br
		}
		writeErr := error(nil)
		if ask {
			writeErr = redisWriteCommand(conn, "ASKING")
			if writeErr == nil {
				_, writeErr = redisReadReply(br)
			}
		}
		if writeErr == nil {
			writeErr = redisWriteCommand(conn, args...)
		}
		if writeErr != nil {
			r.release(addr, conn, false)
			return nil, nil, writeErr
		}
		var replyBytes []byte
		var replyArr [][]byte
		var readErr error
		if wantArray {
			replyArr, readErr = redisReadArray(br)
		} else {
			replyBytes, readErr = redisReadReply(br)
		}
		if readErr != nil {
			if next, isAsk, ok := parseRedisRedirect(readErr); ok {
				r.release(addr, conn, false)
				addr = next
				ask = isAsk
				continue
			}
			r.release(addr, conn, false)
			return nil, nil, readErr
		}
		r.release(addr, conn, true)
		return replyBytes, replyArr, nil
	}
	return nil, nil, errors.New("redis cluster redirect limit exceeded")
}

func (r *redisCacheClient) exec(args []string, wantArray bool) ([]byte, [][]byte, error) {
	if r == nil {
		return nil, nil, errors.New("redis disabled")
	}
	if r.isClosed() {
		return nil, nil, errors.New("redis closed")
	}
	// Sentinel mode: resolve master and retry once on network failure.
	if len(r.opts.SentinelAddrs) > 0 && r.opts.MasterName != "" {
		master, err := r.resolveMaster()
		if err != nil {
			return nil, nil, err
		}
		b, a, err := r.execOn(master, args, wantArray)
		if err != nil && !strings.HasPrefix(err.Error(), "redis error:") {
			r.invalidateMaster()
			if master2, merr := r.resolveMaster(); merr == nil {
				return r.execOn(master2, args, wantArray)
			}
		}
		return b, a, err
	}
	addrs := r.opts.Addrs
	if len(addrs) == 0 {
		return nil, nil, errors.New("redis 地址未配置")
	}
	if len(addrs) == 1 && !r.opts.Cluster {
		return r.execOn(addrs[0], args, wantArray)
	}
	// Multi-node / Cluster: try a rotating seed, follow MOVED/ASK, and fail over on network errors.
	start := int(r.rr.Add(1) - 1)
	var lastErr error
	for i := 0; i < len(addrs)+2; i++ {
		addr := addrs[(start+i)%len(addrs)]
		b, a, err := r.execOn(addr, args, wantArray)
		if err == nil {
			return b, a, nil
		}
		lastErr = err
		if strings.HasPrefix(err.Error(), "redis error:") {
			// Server-side error (e.g. WRONGTYPE): do not retry other seeds.
			return nil, nil, err
		}
	}
	return nil, nil, lastErr
}

// Do executes an arbitrary Redis command and returns the raw reply bytes (nil for null bulk reply).
func (r *redisCacheClient) Do(args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("empty redis command")
	}
	b, _, err := r.exec(args, false)
	return b, err
}

// DoArray executes a Redis command returning an array reply (HGETALL/LRANGE/SMEMBERS/etc.).
func (r *redisCacheClient) DoArray(args ...string) ([][]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("empty redis command")
	}
	_, a, err := r.exec(args, true)
	return a, err
}

func (r *redisCacheClient) Get(key string) ([]byte, bool) {
	reply, err := r.do("GET", key)
	if err != nil || reply == nil {
		return nil, false
	}
	return reply, true
}

func (r *redisCacheClient) Set(key string, value []byte, ttlMs int64) {
	if ttlMs < 1 {
		ttlMs = 1
	}
	_, _ = r.do("SET", key, string(value), "PX", strconv.FormatInt(ttlMs, 10))
}

func (r *redisCacheClient) PExpire(key string, ttlMs int64) bool {
	if ttlMs < 1 {
		ttlMs = 1
	}
	reply, err := r.do("PEXPIRE", key, strconv.FormatInt(ttlMs, 10))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(reply)) == "1"
}

func (r *redisCacheClient) SetNX(key, value string, ttlMs int64) bool {
	if ttlMs < 1 {
		ttlMs = 1
	}
	reply, err := r.do("SET", key, value, "NX", "PX", strconv.FormatInt(ttlMs, 10))
	return err == nil && reply != nil && strings.EqualFold(strings.TrimSpace(string(reply)), "OK")
}

func (r *redisCacheClient) RPush(key, value string) error {
	_, err := r.do("RPUSH", key, value)
	return err
}

func (r *redisCacheClient) LTrim(key string, start, stop int64) error {
	_, err := r.do("LTRIM", key, strconv.FormatInt(start, 10), strconv.FormatInt(stop, 10))
	return err
}

func (r *redisCacheClient) LRange(key string, start, stop int64) ([][]byte, error) {
	return r.DoArray("LRANGE", key, strconv.FormatInt(start, 10), strconv.FormatInt(stop, 10))
}

func (r *redisCacheClient) Expire(key string, ttlSec int64) error {
	if ttlSec < 1 {
		ttlSec = 1
	}
	_, err := r.do("EXPIRE", key, strconv.FormatInt(ttlSec, 10))
	return err
}

func (r *redisCacheClient) HSet(key, field, value string) error {
	_, err := r.do("HSET", key, field, value)
	return err
}

func (r *redisCacheClient) HGet(key, field string) ([]byte, bool, error) {
	reply, err := r.do("HGET", key, field)
	if err != nil || reply == nil {
		return nil, false, err
	}
	return reply, true, nil
}

func (r *redisCacheClient) HGetAll(key string) (map[string][]byte, error) {
	arr, err := r.DoArray("HGETALL", key)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(arr)/2)
	for i := 0; i+1 < len(arr); i += 2 {
		out[string(arr[i])] = arr[i+1]
	}
	return out, nil
}

func (r *redisCacheClient) HIncrBy(key, field string, delta int64) (int64, error) {
	reply, err := r.do("HINCRBY", key, field, strconv.FormatInt(delta, 10))
	if err != nil {
		return 0, err
	}
	return parseRedisInt(reply)
}

func (r *redisCacheClient) HIncrByFloat(key, field string, delta float64) (float64, error) {
	reply, err := r.do("HINCRBYFLOAT", key, field, strconv.FormatFloat(delta, 'f', -1, 64))
	if err != nil {
		return 0, err
	}
	return parseRedisFloat(reply)
}

func (r *redisCacheClient) SAdd(key string, members ...string) error {
	if len(members) == 0 {
		return nil
	}
	args := append([]string{"SADD", key}, members...)
	_, err := r.do(args...)
	return err
}

func (r *redisCacheClient) SRem(key string, members ...string) error {
	if len(members) == 0 {
		return nil
	}
	args := append([]string{"SREM", key}, members...)
	_, err := r.do(args...)
	return err
}

func (r *redisCacheClient) SMembers(key string) ([][]byte, error) {
	return r.DoArray("SMEMBERS", key)
}

// do is the legacy method kept for cache helpers (GET/SET/DEL/INCRBY/INCRBYFLOAT).
func (r *redisCacheClient) do(args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("empty redis command")
	}
	return r.Do(args...)
}

// Del removes one or more keys.
func (r *redisCacheClient) Del(keys ...string) int {
	if len(keys) == 0 {
		return 0
	}
	reply, err := r.do(append([]string{"DEL"}, keys...)...)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(reply)))
	return n
}

func (r *redisCacheClient) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	pools := r.pools
	r.pools = map[string]chan net.Conn{}
	r.mu.Unlock()
	for _, p := range pools {
		for {
			select {
			case conn := <-p:
				_ = conn.Close()
			default:
				p = nil
			}
			if p == nil {
				break
			}
		}
	}
}
