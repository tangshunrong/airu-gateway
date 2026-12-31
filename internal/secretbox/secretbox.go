// Package secretbox provides optional field-level encryption at rest with pluggable key sources:
// local AES-256-GCM master key (env/file), Vault KV v2 key fetch, Vault Transit remote encryption,
// and AWS KMS symmetric Encrypt/Decrypt (pure standard library, no SDK dependencies).
package secretbox

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	PrefixLocal  = "enc:v1:"
	PrefixVault  = "enc:vault:"
	PrefixAWSKMS = "enc:awskms:"
)

// Options configures the encryption codec. It is intentionally decoupled from the config package
// to avoid import cycles; the app layer maps config.EncryptionConfig onto it.
type Options struct {
	KeySource        string // local | vault | vault-transit | aws-kms
	KeyFile          string // local: file containing base64/hex 32-byte key (or env:NAME)
	VaultAddr        string
	VaultToken       string
	VaultSecretPath  string
	VaultKeyField    string
	VaultTransitKey  string
	AWSRegion        string
	AWSKMSKeyID      string
	AWSEndpoint      string
	AWSAccessKey     string
	AWSSecretKey     string
	AWSSessionToken  string
	HTTPTimeout      time.Duration
	PreviousKeyFiles []string // local master key files (base64/hex) used only for decrypting older ciphertext
	PreviousKeys     []string // raw previous keys (base64/hex)
}

// Codec encrypts and decrypts individual string fields.
type Codec interface {
	SealString(plain string) (string, error)
	OpenString(value string) (string, error)
	Mode() string
}

var (
	globalMu sync.RWMutex
	global   Codec
)

// SetCodec installs the process-wide codec (nil disables encryption).
func SetCodec(c Codec) {
	globalMu.Lock()
	global = c
	globalMu.Unlock()
}

// CurrentCodec returns the active codec (may be nil).
func CurrentCodec() Codec {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return global
}

// Enabled reports whether a codec is configured. When encryption is disabled in config but
// key material is still available, a decrypt-only codec may be installed: it reads existing
// ciphertext so the config can be re-saved as plaintext, while SealString passes values through.
func Enabled() bool { return CurrentCodec() != nil }

// ringCodec seals with the primary codec and falls back to previous codecs when decrypting.
type ringCodec struct {
	primary  Codec
	previous []Codec
}

func (c *ringCodec) SealString(s string) (string, error) { return c.primary.SealString(s) }
func (c *ringCodec) OpenString(s string) (string, error) {
	plain, err := c.primary.OpenString(s)
	if err == nil {
		return plain, nil
	}
	for _, prev := range c.previous {
		if p, perr := prev.OpenString(s); perr == nil {
			return p, nil
		}
	}
	return "", err
}
func (c *ringCodec) Mode() string { return "ring:" + c.primary.Mode() }

func wrapKeyRing(primary Codec, opts Options, env func(string) string) (Codec, error) {
	if primary == nil {
		return nil, nil
	}
	rawKeys := append([]string(nil), opts.PreviousKeys...)
	if ev := env("AIRU_MASTER_KEY_PREVIOUS"); ev != "" {
		for _, part := range strings.FieldsFunc(ev, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
			if p := strings.TrimSpace(part); p != "" {
				rawKeys = append(rawKeys, p)
			}
		}
	}
	var prevs []Codec
	seen := map[string]bool{}
	addKey := func(raw, label string) error {
		key, err := ParseKey(raw)
		if err != nil {
			return fmt.Errorf("解析旧主密钥%s失败：%v", label, err)
		}
		if seen[string(key)] {
			return nil
		}
		seen[string(key)] = true
		c, err := NewLocalCodec(key)
		if err != nil {
			return err
		}
		prevs = append(prevs, c)
		return nil
	}
	for _, raw := range rawKeys {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if err := addKey(raw, ""); err != nil {
			return nil, err
		}
	}
	for _, f := range opts.PreviousKeyFiles {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		var raw string
		if strings.HasPrefix(f, "env:") {
			raw = strings.TrimSpace(env(strings.TrimPrefix(f, "env:")))
		} else {
			data, err := readFile(f)
			if err != nil {
				return nil, fmt.Errorf("读取旧主密钥文件失败（%s）：%v", f, err)
			}
			raw = strings.TrimSpace(string(data))
		}
		if raw == "" {
			continue
		}
		if err := addKey(raw, "（"+f+"）"); err != nil {
			return nil, err
		}
	}
	if len(prevs) == 0 {
		return primary, nil
	}
	return &ringCodec{primary: primary, previous: prevs}, nil
}

type decryptOnlyCodec struct {
	inner Codec
}

// NewDecryptOnly wraps inner so existing ciphertext can still be opened while sealing writes plaintext.
// It is used when encryption.enabled=false but old encrypted fields remain on disk (key rotation / migration).
func NewDecryptOnly(inner Codec) Codec {
	if inner == nil {
		return nil
	}
	return &decryptOnlyCodec{inner: inner}
}

func (c *decryptOnlyCodec) SealString(s string) (string, error) { return s, nil }
func (c *decryptOnlyCodec) OpenString(s string) (string, error) { return c.inner.OpenString(s) }
func (c *decryptOnlyCodec) Mode() string                        { return "decrypt-only:" + c.inner.Mode() }

// IsEncrypted reports whether value carries a recognized encrypted field prefix.
func IsEncrypted(value string) bool {
	return strings.HasPrefix(value, PrefixLocal) || strings.HasPrefix(value, PrefixVault) || strings.HasPrefix(value, PrefixAWSKMS)
}

// SealString encrypts s with the active codec. When encryption is disabled or s is empty/already encrypted,
// s is returned unchanged.
func SealString(s string) (string, error) {
	c := CurrentCodec()
	if c == nil || s == "" || IsEncrypted(s) {
		return s, nil
	}
	return c.SealString(s)
}

// OpenString decrypts s with the active codec.
func OpenString(s string) (string, error) {
	if s == "" || !IsEncrypted(s) {
		return s, nil
	}
	c := CurrentCodec()
	if c == nil {
		return "", errors.New("字段已加密（enc:...），但未配置静态加密主密钥（encryption）")
	}
	return c.OpenString(s)
}

// ParseKey accepts base64 (standard/raw URL) or hex encoded 32-byte keys.
func ParseKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("空主密钥")
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("主密钥格式无效：需要 32 字节密钥（base64 或 64 位 hex，可用 openssl rand -base64 32 生成）")
}

type localCodec struct {
	key []byte
}

func NewLocalCodec(key []byte) (*localCodec, error) {
	if len(key) != 32 {
		return nil, errors.New("AES-256 主密钥必须为 32 字节")
	}
	return &localCodec{key: append([]byte(nil), key...)}, nil
}

func (c *localCodec) Mode() string { return "local-aes-256-gcm" }

func (c *localCodec) SealString(plain string) (string, error) {
	if IsEncrypted(plain) {
		return plain, nil
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nil, nonce, []byte(plain), nil)
	out := append(nonce, ct...)
	return PrefixLocal + base64.StdEncoding.EncodeToString(out), nil
}

func (c *localCodec) OpenString(value string) (string, error) {
	if !strings.HasPrefix(value, PrefixLocal) {
		if strings.HasPrefix(value, PrefixVault) || strings.HasPrefix(value, PrefixAWSKMS) {
			return "", errors.New("密文来源与当前 encryption.keySource=local 不匹配")
		}
		return value, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, PrefixLocal))
	if err != nil {
		return "", fmt.Errorf("密文格式无效：%v", err)
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return "", errors.New("密文长度无效")
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", errors.New("解密失败（主密钥不匹配或密文损坏）")
	}
	return string(plain), nil
}

// ---------------- Vault Transit / AWS KMS remote codecs ----------------

type vaultTransitCodec struct {
	addr   string
	token  string
	key    string
	client *http.Client
}

func (c *vaultTransitCodec) Mode() string { return "vault-transit" }

func (c *vaultTransitCodec) request(path string, payload map[string]any) (map[string]any, error) {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(c.addr, "/")+"/v1/"+strings.TrimLeft(path, "/"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Vault-Token", c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("Vault Transit 返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("Vault Transit 响应无效：%v", err)
	}
	return out, nil
}

func (c *vaultTransitCodec) SealString(plain string) (string, error) {
	if IsEncrypted(plain) {
		return plain, nil
	}
	out, err := c.request("transit/encrypt/"+url.PathEscape(c.key), map[string]any{"plaintext": base64.StdEncoding.EncodeToString([]byte(plain))})
	if err != nil {
		return "", err
	}
	d, _ := out["data"].(map[string]any)
	ct, _ := d["ciphertext"].(string)
	if ct == "" {
		return "", errors.New("Vault Transit 响应缺少 ciphertext")
	}
	return PrefixVault + ct, nil
}

func (c *vaultTransitCodec) OpenString(value string) (string, error) {
	if !strings.HasPrefix(value, PrefixVault) {
		if strings.HasPrefix(value, PrefixLocal) || strings.HasPrefix(value, PrefixAWSKMS) {
			return "", fmt.Errorf("密文来源与当前 encryption.keySource=vault-transit 不匹配")
		}
		return value, nil
	}
	ct := strings.TrimPrefix(value, PrefixVault)
	out, err := c.request("transit/decrypt/"+url.PathEscape(c.key), map[string]any{"ciphertext": ct})
	if err != nil {
		return "", err
	}
	d, _ := out["data"].(map[string]any)
	pt, _ := d["plaintext"].(string)
	if pt == "" {
		return "", errors.New("Vault Transit 响应缺少 plaintext")
	}
	b, err := base64.StdEncoding.DecodeString(pt)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

type awsKMSCodec struct {
	region, keyID, endpoint string
	accessKey, secretKey    string
	sessionToken            string
	client                  *http.Client
}

func (c *awsKMSCodec) Mode() string { return "aws-kms" }

func awsEscape(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' || ch == '~' {
			b.WriteByte(ch)
		} else if ch == '/' && !encodeSlash {
			b.WriteByte('/')
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func signAWSV4(req *http.Request, body []byte, region, service, accessKey, secretKey, sessionToken string, now time.Time) {
	now = now.UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	host := req.URL.Host
	req.Header.Set("X-Amz-Date", amzDate)
	if sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", sessionToken)
	}
	canonicalURI := awsEscape(req.URL.Path, false)
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	headerVals := map[string]string{"host": host, "x-amz-date": amzDate}
	if ct := req.Header.Get("Content-Type"); ct != "" {
		headerVals["content-type"] = strings.Join(strings.Fields(ct), " ")
	}
	for k, vals := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") && len(vals) > 0 {
			headerVals[lk] = strings.Join(strings.Fields(strings.Join(vals, ",")), " ")
		}
	}
	names := make([]string, 0, len(headerVals))
	for k := range headerVals {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, k := range names {
		ch.WriteString(k + ":" + headerVals[k] + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	sum := sha256.Sum256(body)
	canonicalRequest := req.Method + "\n" + canonicalURI + "\n\n" + ch.String() + "\n" + signedHeaders + "\n" + hex.EncodeToString(sum[:])
	crSum := sha256.Sum256([]byte(canonicalRequest))
	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(crSum[:])
	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+", SignedHeaders="+signedHeaders+", Signature="+sig)
}

func (c *awsKMSCodec) call(target string, payload map[string]any) (map[string]any, error) {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(c.endpoint, "/")+"/", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", target)
	signAWSV4(req, body, c.region, "kms", c.accessKey, c.secretKey, c.sessionToken, time.Now())
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("AWS KMS 返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("AWS KMS 响应无效：%v", err)
	}
	return out, nil
}

func (c *awsKMSCodec) SealString(plain string) (string, error) {
	if IsEncrypted(plain) {
		return plain, nil
	}
	out, err := c.call("TrentService.Encrypt", map[string]any{"KeyId": c.keyID, "Plaintext": base64.StdEncoding.EncodeToString([]byte(plain))})
	if err != nil {
		return "", err
	}
	blob, _ := out["CiphertextBlob"].(string)
	if blob == "" {
		return "", errors.New("AWS KMS 响应缺少 CiphertextBlob")
	}
	raw, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		return "", err
	}
	return PrefixAWSKMS + base64.StdEncoding.EncodeToString(raw), nil
}

func (c *awsKMSCodec) OpenString(value string) (string, error) {
	if !strings.HasPrefix(value, PrefixAWSKMS) {
		if strings.HasPrefix(value, PrefixLocal) || strings.HasPrefix(value, PrefixVault) {
			return "", fmt.Errorf("密文来源与当前 encryption.keySource=aws-kms 不匹配")
		}
		return value, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, PrefixAWSKMS))
	if err != nil {
		return "", err
	}
	out, err := c.call("TrentService.Decrypt", map[string]any{"CiphertextBlob": base64.StdEncoding.EncodeToString(raw)})
	if err != nil {
		return "", err
	}
	pt, _ := out["Plaintext"].(string)
	if pt == "" {
		return "", errors.New("AWS KMS 响应缺少 Plaintext")
	}
	b, err := base64.StdEncoding.DecodeString(pt)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Build constructs a Codec from Options. env is typically os.Getenv (injected for tests).
func Build(opts Options, env func(string) string) (Codec, error) {
	if env == nil {
		env = func(string) string { return "" }
	}
	timeout := opts.HTTPTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	src := strings.ToLower(strings.TrimSpace(opts.KeySource))
	if src == "" {
		src = "local"
	}
	switch src {
	case "local":
		raw := strings.TrimSpace(env("AIRU_MASTER_KEY"))
		if raw == "" && opts.KeyFile != "" {
			keyFile := opts.KeyFile
			if strings.HasPrefix(keyFile, "env:") {
				raw = strings.TrimSpace(env(strings.TrimPrefix(keyFile, "env:")))
			} else if keyFile == "env" {
				raw = strings.TrimSpace(env("AIRU_MASTER_KEY"))
			} else {
				data, err := readFile(keyFile)
				if err != nil {
					return nil, fmt.Errorf("读取主密钥文件失败：%v", err)
				}
				raw = strings.TrimSpace(string(data))
			}
		}
		if raw == "" {
			return nil, errors.New("encryption.keySource=local 需要环境变量 AIRU_MASTER_KEY 或 encryption.keyFile")
		}
		key, err := ParseKey(raw)
		if err != nil {
			return nil, err
		}
		c, err := NewLocalCodec(key)
		if err != nil {
			return nil, err
		}
		return wrapKeyRing(c, opts, env)
	case "vault":
		addr := strings.TrimSpace(opts.VaultAddr)
		if addr == "" {
			addr = strings.TrimSpace(env("AIRU_VAULT_ADDR"))
		}
		if addr == "" {
			addr = strings.TrimSpace(env("VAULT_ADDR"))
		}
		token := strings.TrimSpace(opts.VaultToken)
		if token == "" {
			token = strings.TrimSpace(env("AIRU_VAULT_TOKEN"))
		}
		if token == "" {
			token = strings.TrimSpace(env("VAULT_TOKEN"))
		}
		if addr == "" || token == "" {
			return nil, errors.New("encryption.keySource=vault 需要 vaultAddr/VAULT_ADDR 与 AIRU_VAULT_TOKEN/VAULT_TOKEN")
		}
		path := strings.TrimSpace(opts.VaultSecretPath)
		if path == "" {
			path = "secret/data/airu"
		}
		field := strings.TrimSpace(opts.VaultKeyField)
		if field == "" {
			field = "masterKey"
		}
		req, err := http.NewRequest(http.MethodGet, strings.TrimRight(addr, "/")+"/v1/"+strings.TrimLeft(path, "/"), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Vault-Token", token)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("读取 Vault KV 密钥失败：%v", err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("Vault KV 返回 HTTP %d", resp.StatusCode)
		}
		var out map[string]any
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("Vault KV 响应无效：%v", err)
		}
		d, _ := out["data"].(map[string]any)
		if inner, ok := d["data"].(map[string]any); ok { // KV v2
			d = inner
		}
		keyStr, _ := d[field].(string)
		if keyStr == "" {
			return nil, fmt.Errorf("Vault KV 密钥字段 %s 不存在或为空", field)
		}
		key, err := ParseKey(keyStr)
		if err != nil {
			return nil, err
		}
		c, err := NewLocalCodec(key)
		if err != nil {
			return nil, err
		}
		return wrapKeyRing(c, opts, env)
	case "vault-transit", "vault_transit":
		addr := strings.TrimSpace(opts.VaultAddr)
		if addr == "" {
			addr = strings.TrimSpace(env("AIRU_VAULT_ADDR"))
		}
		if addr == "" {
			addr = strings.TrimSpace(env("VAULT_ADDR"))
		}
		token := strings.TrimSpace(opts.VaultToken)
		if token == "" {
			token = strings.TrimSpace(env("AIRU_VAULT_TOKEN"))
		}
		if token == "" {
			token = strings.TrimSpace(env("VAULT_TOKEN"))
		}
		if addr == "" || token == "" {
			return nil, errors.New("encryption.keySource=vault-transit 需要 vaultAddr/VAULT_ADDR 与 AIRU_VAULT_TOKEN/VAULT_TOKEN")
		}
		key := strings.TrimSpace(opts.VaultTransitKey)
		if key == "" {
			key = "airu"
		}
		return &vaultTransitCodec{addr: strings.TrimRight(addr, "/"), token: token, key: key, client: client}, nil
	case "aws-kms", "awskms", "kms":
		region := strings.TrimSpace(opts.AWSRegion)
		keyID := strings.TrimSpace(opts.AWSKMSKeyID)
		accessKey := strings.TrimSpace(opts.AWSAccessKey)
		if accessKey == "" {
			accessKey = strings.TrimSpace(env("AWS_ACCESS_KEY_ID"))
		}
		secretKey := opts.AWSSecretKey
		if secretKey == "" {
			secretKey = env("AWS_SECRET_ACCESS_KEY")
		}
		token := opts.AWSSessionToken
		if token == "" {
			token = env("AWS_SESSION_TOKEN")
		}
		if region == "" {
			region = strings.TrimSpace(env("AWS_REGION"))
		}
		if region == "" {
			region = strings.TrimSpace(env("AWS_DEFAULT_REGION"))
		}
		if region == "" || keyID == "" || accessKey == "" || secretKey == "" {
			return nil, errors.New("encryption.keySource=aws-kms 需要 awsRegion/AWS_REGION、awsKmsKeyId 以及 AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY")
		}
		endpoint := strings.TrimSpace(opts.AWSEndpoint)
		if endpoint == "" {
			endpoint = "https://kms." + region + ".amazonaws.com"
		}
		return &awsKMSCodec{region: region, keyID: keyID, endpoint: endpoint, accessKey: accessKey, secretKey: secretKey, sessionToken: token, client: client}, nil
	default:
		return nil, fmt.Errorf("不支持的 encryption.keySource：%s（可选 local / vault / vault-transit / aws-kms）", opts.KeySource)
	}
}

// readFile is a small indirection so tests can replace it if needed.
var readFile = func(path string) ([]byte, error) { return osReadFile(path) }
