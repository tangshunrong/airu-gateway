package util

import (
	"bytes"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// IPRule 解析后的 IP 屏蔽规则：单个 IP、CIDR、IPv4/IPv6 范围、IPv4 通配（如 172.16.*.*）。
type IPRule struct {
	Raw      string
	Kind     string // ip | cidr | range | wildcard
	Family   int    // 4 或 6
	IP       net.IP
	Net      *net.IPNet
	Start    net.IP
	End      net.IP
	Wildcard [4]int // -1 表示通配
}

func ipFamily(ip net.IP) int {
	if ip == nil {
		return 0
	}
	if ip.To4() != nil {
		return 4
	}
	return 6
}

// ParseIPRule 解析并校验一条 IP 屏蔽规则。
func ParseIPRule(raw string) (*IPRule, error) {
	text := strings.TrimSpace(raw)
	if text == "" || len(text) > 128 {
		return nil, fmt.Errorf("为空或超过 128 字符")
	}
	for _, r := range text {
		if r <= 32 || r == 127 {
			return nil, fmt.Errorf("包含空白或控制字符")
		}
	}
	s := text
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	if strings.Contains(s, "/") {
		if strings.Count(s, "/") != 1 {
			return nil, fmt.Errorf("CIDR 只能包含一个 /")
		}
		idx := strings.Index(s, "/")
		addr := strings.TrimSpace(s[:idx])
		pfxStr := strings.TrimSpace(s[idx+1:])
		ip := net.ParseIP(addr)
		if ip == nil {
			return nil, fmt.Errorf("CIDR 的地址部分不是有效的 IPv4/IPv6")
		}
		n, err := strconv.Atoi(pfxStr)
		if err != nil {
			return nil, fmt.Errorf("CIDR 前缀长度必须是整数")
		}
		fam := ipFamily(ip)
		maxPfx := 128
		if fam == 4 {
			maxPfx = 32
		}
		if n < 0 || n > maxPfx {
			return nil, fmt.Errorf("CIDR 前缀长度超出范围")
		}
		_, ipnet, err := net.ParseCIDR(addr + "/" + pfxStr)
		if err != nil {
			return nil, fmt.Errorf("CIDR 格式无效")
		}
		return &IPRule{Raw: text, Kind: "cidr", Family: fam, Net: ipnet}, nil
	}
	if strings.Contains(s, "-") {
		parts := strings.Split(s, "-")
		if len(parts) != 2 {
			return nil, fmt.Errorf("范围格式应为 起始IP-结束IP")
		}
		a := net.ParseIP(strings.TrimSpace(parts[0]))
		b := net.ParseIP(strings.TrimSpace(parts[1]))
		if a == nil || b == nil || ipFamily(a) != ipFamily(b) {
			return nil, fmt.Errorf("范围的起止地址必须是同一类型的 IPv4/IPv6")
		}
		if bytes.Compare(a.To16(), b.To16()) > 0 {
			return nil, fmt.Errorf("范围的起始 IP 不能大于结束 IP")
		}
		return &IPRule{Raw: text, Kind: "range", Family: ipFamily(a), Start: a, End: b}, nil
	}
	if strings.Contains(s, "*") {
		segs := strings.Split(s, ".")
		if len(segs) != 4 {
			return nil, fmt.Errorf("IPv4 通配应为 4 段，例如 192.168.1.* 或 172.16.*.*")
		}
		var wc [4]int
		for i, seg := range segs {
			if seg == "*" {
				wc[i] = -1
				continue
			}
			if seg == "" || len(seg) > 3 {
				return nil, fmt.Errorf("IPv4 通配段只能是 0-255 的数字或 *")
			}
			n, err := strconv.Atoi(seg)
			if err != nil || n < 0 || n > 255 {
				return nil, fmt.Errorf("IPv4 通配段只能是 0-255 的数字或 *")
			}
			wc[i] = n
		}
		return &IPRule{Raw: text, Kind: "wildcard", Family: 4, Wildcard: wc}, nil
	}
	if ip := net.ParseIP(s); ip != nil {
		return &IPRule{Raw: text, Kind: "ip", Family: ipFamily(ip), IP: ip}, nil
	}
	return nil, fmt.Errorf("应为 IPv4/IPv6、CIDR（10.0.0.0/8）、IPv4 范围（192.168.1.10-192.168.1.20）或 IPv4 通配（192.168.1.*）")
}

// Match 判断 IP 是否命中规则（ipStr 应已规范化；内部再做一次 ParseIP 校验）。
func (r *IPRule) Match(ipStr string) bool {
	if r == nil {
		return false
	}
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	switch r.Kind {
	case "ip":
		return ip.Equal(r.IP)
	case "cidr":
		if r.Family == 4 && ip.To4() == nil {
			return false
		}
		if r.Family == 6 && ip.To4() != nil {
			return false
		}
		return r.Net != nil && r.Net.Contains(ip)
	case "range":
		if r.Family == 4 {
			if ip.To4() == nil {
				return false
			}
		} else if ip.To4() != nil {
			return false
		}
		a := ip.To16()
		return a != nil && bytes.Compare(a, r.Start.To16()) >= 0 && bytes.Compare(a, r.End.To16()) <= 0
	case "wildcard":
		v4 := ip.To4()
		if v4 == nil {
			return false
		}
		for i := 0; i < 4; i++ {
			if r.Wildcard[i] != -1 && r.Wildcard[i] != int(v4[i]) {
				return false
			}
		}
		return true
	}
	return false
}
