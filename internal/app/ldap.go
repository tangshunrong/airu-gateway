package app

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// Minimal LDAP v3 client (simple bind + search) implemented with BER encoding only, no dependencies.

func berLen(n int) []byte {
	if n < 128 {
		return []byte{byte(n)}
	}
	var b []byte
	for v := n; v > 0; v >>= 8 {
		b = append([]byte{byte(v & 0xff)}, b...)
	}
	return append([]byte{byte(0x80 | len(b))}, b...)
}

func berTLV(tag byte, value []byte) []byte {
	out := make([]byte, 0, 1+4+len(value))
	out = append(out, tag)
	out = append(out, berLen(len(value))...)
	out = append(out, value...)
	return out
}

func berInt(tag byte, v int) []byte {
	if v == 0 {
		return berTLV(tag, []byte{0})
	}
	var b []byte
	n := v
	for n > 0 {
		b = append([]byte{byte(n & 0xff)}, b...)
		n >>= 8
	}
	if b[0]&0x80 != 0 {
		b = append([]byte{0}, b...)
	}
	return berTLV(tag, b)
}

func berStr(tag byte, s string) []byte { return berTLV(tag, []byte(s)) }

func berParse(data []byte) (tag byte, value []byte, rest []byte, err error) {
	if len(data) < 2 {
		return 0, nil, nil, errors.New("BER 数据过短")
	}
	tag = data[0]
	l := int(data[1])
	off := 2
	if l&0x80 != 0 {
		n := l & 0x7f
		if n == 0 || n > 4 || len(data) < 2+n {
			return 0, nil, nil, errors.New("BER 长度无效")
		}
		l = 0
		for i := 0; i < n; i++ {
			l = l<<8 | int(data[2+i])
		}
		off = 2 + n
	}
	if l < 0 || len(data) < off+l {
		return 0, nil, nil, errors.New("BER 数据截断")
	}
	return tag, data[off : off+l], data[off+l:], nil
}

func berIntValue(b []byte) int {
	v := 0
	for _, x := range b {
		v = v<<8 | int(x)
	}
	return v
}

type ldapConn struct {
	conn net.Conn
	seq  int
}

func (c *ldapConn) send(msgID int, op []byte) error {
	body := append(berInt(0x02, msgID), op...)
	_, err := c.conn.Write(berTLV(0x30, body))
	return err
}

func (c *ldapConn) readMessage() (int, byte, []byte, error) {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c.conn, hdr); err != nil {
		return 0, 0, nil, err
	}
	if hdr[0] != 0x30 {
		return 0, 0, nil, errors.New("LDAP 响应不是 SEQUENCE")
	}
	l := int(hdr[1])
	var buf []byte
	if l&0x80 != 0 {
		n := l & 0x7f
		if n == 0 || n > 4 {
			return 0, 0, nil, errors.New("LDAP 响应长度无效")
		}
		lb := make([]byte, n)
		if _, err := io.ReadFull(c.conn, lb); err != nil {
			return 0, 0, nil, err
		}
		l = 0
		for _, x := range lb {
			l = l<<8 | int(x)
		}
	}
	if l <= 0 || l > 8*1024*1024 {
		return 0, 0, nil, errors.New("LDAP 响应长度异常")
	}
	buf = make([]byte, l)
	if _, err := io.ReadFull(c.conn, buf); err != nil {
		return 0, 0, nil, err
	}
	tag, val, rest, err := berParse(buf)
	if err != nil || tag != 0x02 {
		return 0, 0, nil, errors.New("LDAP 响应缺少 messageID")
	}
	_ = rest
	msgID := berIntValue(val)
	opTag, opVal, _, err := berParse(buf[len(berTLV(0x02, val)):])
	if err != nil {
		return 0, 0, nil, err
	}
	return msgID, opTag, opVal, nil
}

func ldapResultCode(opVal []byte) (int, string) {
	tag, val, rest, err := berParse(opVal)
	if err != nil || tag != 0x0a {
		return -1, "LDAP 响应格式无效"
	}
	code := berIntValue(val)
	_, matched, _, _ := berParse(rest)
	diag := ""
	if len(rest) > 0 {
		tag2, val2, _, err2 := berParse(rest)
		if err2 == nil && tag2 == 0x04 {
			diag = string(val2)
		}
	}
	_ = matched
	return code, diag
}

func (c *ldapConn) bind(dn, password string) (int, string, error) {
	c.seq++
	msgID := c.seq
	body := append(berInt(0x02, 3), berStr(0x04, dn)...)
	body = append(body, berStr(0x80, password)...)
	if err := c.send(msgID, berTLV(0x60, body)); err != nil {
		return -1, "", err
	}
	for {
		id, tag, val, err := c.readMessage()
		if err != nil {
			return -1, "", err
		}
		if id != msgID {
			continue
		}
		if tag != 0x61 {
			return -1, "", fmt.Errorf("LDAP Bind 响应类型异常（0x%02x）", tag)
		}
		code, diag := ldapResultCode(val)
		return code, diag, nil
	}
}

func (c *ldapConn) startTLS(host string, tlsCfg *tls.Config) error {
	c.seq++
	msgID := c.seq
	// ExtendedRequest [APPLICATION 23] { requestName [0] OID }
	op := berTLV(0x77, berStr(0x80, "1.3.6.1.4.1.1466.20037"))
	if err := c.send(msgID, op); err != nil {
		return err
	}
	for {
		id, tag, val, err := c.readMessage()
		if err != nil {
			return err
		}
		if id != msgID {
			continue
		}
		if tag != 0x78 {
			return errors.New("LDAP StartTLS 响应类型异常")
		}
		code, diag := ldapResultCode(val)
		if code != 0 {
			return fmt.Errorf("LDAP StartTLS 失败（code=%d %s）", code, diag)
		}
		break
	}
	cfg := tlsCfg.Clone()
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	tc := tls.Client(c.conn, cfg)
	if err := tc.Handshake(); err != nil {
		return fmt.Errorf("LDAP StartTLS 握手失败：%v", err)
	}
	c.conn = tc
	return nil
}

func ldapEscapeFilter(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '*', '(', ')', '\x00':
			fmt.Fprintf(&b, "\\%02x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func ldapUnescapeValue(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ldapBuildFilter builds a BER filter for the supported subset: (attr=value), (&...), (|...), (!...), (attr=*).
func ldapBuildFilter(expr string) ([]byte, error) {
	expr = strings.TrimSpace(expr)
	if !strings.HasPrefix(expr, "(") || !strings.HasSuffix(expr, ")") {
		return nil, errors.New("LDAP filter 语法无效")
	}
	inner := strings.TrimSpace(expr[1 : len(expr)-1])
	if inner == "" {
		return nil, errors.New("LDAP filter 为空")
	}
	switch inner[0] {
	case '&', '|':
		tag := byte(0xa0)
		if inner[0] == '|' {
			tag = 0xa1
		}
		var children []byte
		rest := inner[1:]
		for strings.TrimSpace(rest) != "" {
			rest = strings.TrimSpace(rest)
			if !strings.HasPrefix(rest, "(") {
				return nil, errors.New("LDAP filter 子表达式无效")
			}
			depth := 0
			end := -1
			for i := 0; i < len(rest); i++ {
				if rest[i] == '(' {
					depth++
				} else if rest[i] == ')' {
					depth--
					if depth == 0 {
						end = i
						break
					}
				}
			}
			if end < 0 {
				return nil, errors.New("LDAP filter 括号不匹配")
			}
			child, err := ldapBuildFilter(rest[:end+1])
			if err != nil {
				return nil, err
			}
			children = append(children, child...)
			rest = rest[end+1:]
		}
		if len(children) == 0 {
			return nil, errors.New("LDAP filter 组合为空")
		}
		return berTLV(tag, children), nil
	case '!':
		inner = strings.TrimSpace(inner[1:])
		if !strings.HasPrefix(inner, "(") || !strings.HasSuffix(inner, ")") {
			return nil, errors.New("LDAP filter ! 表达式无效")
		}
		child, err := ldapBuildFilter(inner)
		if err != nil {
			return nil, err
		}
		return berTLV(0xa2, child), nil
	default:
		eq := strings.IndexByte(inner, '=')
		if eq <= 0 {
			return nil, errors.New("LDAP filter 缺少 =")
		}
		attr := strings.TrimSpace(inner[:eq])
		val := strings.TrimSpace(inner[eq+1:])
		if strings.ContainsAny(attr, "()=<>~ ") {
			return nil, errors.New("LDAP filter 属性名无效")
		}
		if val == "*" {
			return berStr(0x87, attr), nil
		}
		val = ldapUnescapeValue(val)
		body := append(berStr(0x04, attr), berStr(0x04, val)...)
		return berTLV(0xa3, body), nil
	}
}

type ldapSearchResult struct {
	DN         string
	Attributes map[string][]string
}

func ldapParseEntry(val []byte) (*ldapSearchResult, error) {
	tag, dnVal, rest, err := berParse(val)
	if err != nil || tag != 0x04 {
		return nil, errors.New("LDAP entry 缺少 DN")
	}
	tag, attrsVal, _, err := berParse(rest)
	if err != nil || tag != 0x30 {
		return nil, errors.New("LDAP entry 缺少属性列表")
	}
	res := &ldapSearchResult{DN: string(dnVal), Attributes: map[string][]string{}}
	cur := attrsVal
	for len(cur) > 0 {
		t, av, r, err := berParse(cur)
		if err != nil {
			return nil, err
		}
		cur = r
		if t != 0x30 {
			continue
		}
		at, nameVal, ar, err := berParse(av)
		if err != nil || at != 0x04 {
			continue
		}
		vt, setVal, _, err := berParse(ar)
		if err != nil || (vt != 0x31 && vt != 0x30) {
			continue
		}
		name := strings.ToLower(string(nameVal))
		vals := []string{}
		vc := setVal
		for len(vc) > 0 {
			ot, ov, vr, err := berParse(vc)
			if err != nil {
				break
			}
			vc = vr
			if ot == 0x04 {
				vals = append(vals, string(ov))
			}
		}
		res.Attributes[name] = append(res.Attributes[name], vals...)
	}
	return res, nil
}

func ldapSearch(c *ldapConn, baseDN, filter string, attrs []string, timeout time.Duration) ([]*ldapSearchResult, int, string, error) {
	c.seq++
	msgID := c.seq
	filterBER, err := ldapBuildFilter(filter)
	if err != nil {
		return nil, -1, "", err
	}
	attrSeq := []byte{}
	for _, a := range attrs {
		attrSeq = append(attrSeq, berStr(0x04, a)...)
	}
	body := berStr(0x04, baseDN)
	body = append(body, berInt(0x0a, 2)...) // scope: wholeSubtree
	body = append(body, berInt(0x0a, 0)...) // derefAliases: never
	body = append(body, berInt(0x02, 2)...) // sizeLimit
	limitSec := int(timeout.Seconds())
	if limitSec < 1 {
		limitSec = 1
	}
	body = append(body, berInt(0x02, limitSec)...)
	body = append(body, berTLV(0x01, []byte{0})...) // typesOnly false
	body = append(body, filterBER...)
	body = append(body, berTLV(0x30, attrSeq)...)
	if err := c.send(msgID, berTLV(0x63, body)); err != nil {
		return nil, -1, "", err
	}
	var results []*ldapSearchResult
	for {
		id, tag, val, err := c.readMessage()
		if err != nil {
			return nil, -1, "", err
		}
		if id != msgID {
			continue
		}
		switch tag {
		case 0x64:
			entry, perr := ldapParseEntry(val)
			if perr == nil {
				results = append(results, entry)
			}
			if len(results) >= 5 {
				return results, 0, "", nil
			}
		case 0x65:
			code, diag := ldapResultCode(val)
			return results, code, diag, nil
		default:
			return nil, -1, "", fmt.Errorf("LDAP Search 响应类型异常（0x%02x）", tag)
		}
	}
}

func ldapNormalizeGroup(s string) string {
	g := strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(g, "cn=") {
		if idx := strings.Index(g, ","); idx > 3 {
			g = g[3:idx]
		} else {
			g = g[3:]
		}
	}
	return strings.TrimSpace(g)
}

func ldapGroupMatches(groups, wanted []string) bool {
	for _, g := range groups {
		ng := ldapNormalizeGroup(g)
		for _, w := range wanted {
			w = strings.TrimSpace(w)
			if w == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(g), w) || strings.EqualFold(ldapNormalizeGroup(w), ng) {
				return true
			}
		}
	}
	return false
}

// LDAPIdentity is the result of a successful LDAP login.
type LDAPIdentity struct {
	Username string
	DN       string
	Groups   []string
	Org      string
	Role     string
}

// AuthenticateLDAP binds with the service account, searches the user entry, then verifies the user password.
func AuthenticateLDAP(cfg config.LDAPConfig, username, password string) (*LDAPIdentity, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil, errors.New("用户名或密码为空")
	}
	if strings.ContainsAny(username, "\x00\r\n") {
		return nil, errors.New("用户名无效")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "ldap" && u.Scheme != "ldaps") || u.Hostname() == "" {
		return nil, errors.New("LDAP URL 无效")
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "ldaps" {
			port = "636"
		} else {
			port = "389"
		}
	}
	host := u.Hostname()
	addr := net.JoinHostPort(host, port)
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	dialer := &net.Dialer{Timeout: timeout}
	rawConn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("连接 LDAP 失败：%v", err)
	}
	_ = rawConn.SetDeadline(time.Now().Add(timeout))
	conn := rawConn
	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec
	if cfg.TLSCAFile != "" {
		pemData, rerr := os.ReadFile(cfg.TLSCAFile)
		if rerr != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("读取 LDAP CA 文件失败：%v", rerr)
		}
		pool, _ := x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemData) {
			_ = conn.Close()
			return nil, errors.New("LDAP CA 文件中没有有效 PEM 证书")
		}
		tlsCfg.RootCAs = pool
	}
	if u.Scheme == "ldaps" {
		tc := tls.Client(conn, tlsCfg)
		if err := tc.Handshake(); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("LDAP TLS 握手失败：%v", err)
		}
		conn = tc
	}
	lc := &ldapConn{conn: conn}
	defer conn.Close()
	if u.Scheme == "ldap" && cfg.StartTLS {
		if err := lc.startTLS(host, tlsCfg); err != nil {
			return nil, err
		}
		conn = lc.conn
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	if code, diag, err := lc.bind(cfg.BindDN, cfg.BindPassword); err != nil {
		return nil, err
	} else if code != 0 {
		return nil, fmt.Errorf("LDAP 服务账号绑定失败（code=%d %s）", code, diag)
	}
	filter := strings.ReplaceAll(cfg.UserFilter, "{username}", ldapEscapeFilter(username))
	attrs := []string{"dn"}
	if cfg.GroupAttribute != "" {
		attrs = append(attrs, cfg.GroupAttribute)
	}
	if cfg.OrgAttribute != "" {
		attrs = append(attrs, cfg.OrgAttribute)
	}
	entries, code, diag, err := ldapSearch(lc, cfg.BaseDN, filter, attrs, timeout)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("LDAP 用户搜索失败（code=%d %s）", code, diag)
	}
	if len(entries) == 0 {
		return nil, errors.New("LDAP 用户不存在")
	}
	if len(entries) > 1 {
		return nil, errors.New("LDAP 用户搜索匹配到多个条目，请收紧 userFilter")
	}
	entry := entries[0]
	code, _, err = lc.bind(entry.DN, password)
	if err != nil {
		return nil, fmt.Errorf("LDAP 用户绑定失败：%v", err)
	}
	if code != 0 {
		return nil, errors.New("LDAP 用户名或密码错误")
	}
	groups := []string{}
	if cfg.GroupAttribute != "" {
		groups = append(groups, entry.Attributes[strings.ToLower(cfg.GroupAttribute)]...)
	}
	role := cfg.DefaultRole
	if role != RoleAdmin {
		role = RoleViewer
	}
	if ldapGroupMatches(groups, cfg.SuperuserGroups) {
		role = RoleSuperuser
	} else if ldapGroupMatches(groups, cfg.AdminGroups) {
		role = RoleAdmin
	} else if ldapGroupMatches(groups, cfg.OrgAdminGroups) && role == RoleViewer {
		role = RoleOrgAdmin
	}
	org := ""
	if cfg.OrgAttribute != "" {
		if vals := entry.Attributes[strings.ToLower(cfg.OrgAttribute)]; len(vals) > 0 {
			org = strings.TrimSpace(vals[0])
			if len([]rune(org)) > 100 || strings.ContainsAny(org, "\r\n\t") {
				org = ""
			}
		}
	}
	return &LDAPIdentity{Username: username, DN: entry.DN, Groups: groups, Org: org, Role: role}, nil
}
