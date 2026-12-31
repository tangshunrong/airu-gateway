package prom

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const MaxNPUTargets = 64

var (
	cidrRe  = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})/(\d{1,2})$`)
	shortRe = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})-(\d{1,3})(:\d{1,5})?$`)
	fullRe  = regexp.MustCompile(`^(\d{1,3}\.\d{1,3}\.\d{1,3}\.)(\d{1,3})-(\d{1,3}\.\d{1,3}\.\d{1,3}\.)(\d{1,3})(:\d{1,5})?$`)
)

func validOctets(nums []int) bool {
	for _, n := range nums {
		if n < 0 || n > 255 {
			return false
		}
	}
	return true
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// expandTargetToken 展开单个标识中的 IPv4 段写法，其余原样返回。
func expandTargetToken(text string) ([]string, error) {
	if m := cidrRe.FindStringSubmatch(text); m != nil {
		oct := []int{atoi(m[1]), atoi(m[2]), atoi(m[3]), atoi(m[4])}
		prefix := atoi(m[5])
		if !validOctets(oct) || prefix > 32 {
			return nil, fmt.Errorf("IP 段无效：%s", text)
		}
		count := 1 << (32 - prefix)
		if count > MaxNPUTargets {
			return nil, fmt.Errorf("IP 段 %s 过大（最多展开 %d 个地址）", text, MaxNPUTargets)
		}
		base := uint32(oct[0])<<24 | uint32(oct[1])<<16 | uint32(oct[2])<<8 | uint32(oct[3])
		var mask uint32
		if prefix != 0 {
			mask = ^uint32(0) << (32 - prefix)
		}
		start := base & mask
		out := make([]string, 0, count)
		for i := 0; i < count; i++ {
			v := start + uint32(i)
			out = append(out, fmt.Sprintf("%d.%d.%d.%d", (v>>24)&255, (v>>16)&255, (v>>8)&255, v&255))
		}
		return out, nil
	}
	if m := shortRe.FindStringSubmatch(text); m != nil {
		head := []int{atoi(m[1]), atoi(m[2]), atoi(m[3])}
		start, end := atoi(m[4]), atoi(m[5])
		if !validOctets([]int{head[0], head[1], head[2], start, end}) || end < start {
			return nil, fmt.Errorf("IP 段无效：%s", text)
		}
		if end-start+1 > MaxNPUTargets {
			return nil, fmt.Errorf("IP 段 %s 过大（最多展开 %d 个地址）", text, MaxNPUTargets)
		}
		suffix := m[6]
		out := make([]string, 0, end-start+1)
		for i := start; i <= end; i++ {
			out = append(out, fmt.Sprintf("%d.%d.%d.%d%s", head[0], head[1], head[2], i, suffix))
		}
		return out, nil
	}
	if m := fullRe.FindStringSubmatch(text); m != nil {
		if m[1] != m[3] {
			return nil, fmt.Errorf("IP 段无效（起止 IP 前三段需一致）：%s", text)
		}
		prefix := strings.TrimSuffix(m[1], ".")
		parts := strings.Split(prefix, ".")
		head := []int{atoi(parts[0]), atoi(parts[1]), atoi(parts[2])}
		start, end := atoi(m[2]), atoi(m[4])
		if !validOctets([]int{head[0], head[1], head[2], start, end}) || end < start {
			return nil, fmt.Errorf("IP 段无效：%s", text)
		}
		if end-start+1 > MaxNPUTargets {
			return nil, fmt.Errorf("IP 段 %s 过大（最多展开 %d 个地址）", text, MaxNPUTargets)
		}
		suffix := m[5]
		out := make([]string, 0, end-start+1)
		for i := start; i <= end; i++ {
			out = append(out, fmt.Sprintf("%d.%d.%d.%d%s", head[0], head[1], head[2], i, suffix))
		}
		return out, nil
	}
	return []string{text}, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ParseTargetListAny 兼容字符串、字符串数组与 []any（来自 JSON）。
func ParseTargetListAny(raw any) ([]string, error) {
	switch v := raw.(type) {
	case nil:
		return []string{}, nil
	case string:
		return ParseTargetList(v)
	case []string:
		return ParseTargetList(v)
	case []any:
		items := make([]string, 0, len(v))
		for _, it := range v {
			if it != nil {
				items = append(items, fmt.Sprint(it))
			}
		}
		return ParseTargetList(items)
	default:
		return ParseTargetList(fmt.Sprint(v))
	}
}

// ParseTargetList 解析实例标识列表：支持多值分隔、去重与 IPv4 段展开。
func ParseTargetList(raw any) ([]string, error) {
	if raw == nil {
		return []string{}, nil
	}
	var items []string
	switch v := raw.(type) {
	case []string:
		items = v
	case []any:
		for _, x := range v {
			if x != nil {
				items = append(items, fmt.Sprint(x))
			}
		}
	case string:
		items = splitTargets(v)
	default:
		items = splitTargets(fmt.Sprint(v))
	}
	out := make([]string, 0)
	seen := map[string]bool{}
	push := func(s string) error {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return nil
		}
		if len([]rune(s)) > 255 {
			r := []rune(s)
			return fmt.Errorf("实例标识过长：%s…", string(r[:40]))
		}
		if hasControl(s) {
			return fmt.Errorf("实例标识包含控制字符")
		}
		seen[s] = true
		out = append(out, s)
		if len(out) > MaxNPUTargets {
			return fmt.Errorf("实例标识数量不能超过 %d 个", MaxNPUTargets)
		}
		return nil
	}
	for _, item := range items {
		text := strings.TrimSpace(item)
		if text == "" {
			continue
		}
		expanded, err := expandTargetToken(text)
		if err != nil {
			return nil, err
		}
		for _, e := range expanded {
			if err := push(e); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

var targetSplitRe = regexp.MustCompile(`[,\s，]+`)

func splitTargets(s string) []string {
	return targetSplitRe.Split(s, -1)
}

// ParseChipList 解析 NPU 卡号：0,1,2 / 0 1 2 / 0-3，返回去重后的字符串数组。
func ParseChipList(raw any) ([]string, error) {
	if raw == nil {
		return []string{}, nil
	}
	var items []string
	switch v := raw.(type) {
	case string:
		items = targetSplitRe.Split(v, -1)
	case []string:
		items = v
	case []any:
		for _, x := range v {
			if x != nil {
				items = append(items, fmt.Sprint(x))
			}
		}
	default:
		items = targetSplitRe.Split(fmt.Sprint(v), -1)
	}
	out := make([]string, 0)
	seen := map[string]bool{}
	push := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, item := range items {
		text := strings.TrimSpace(item)
		if text == "" {
			continue
		}
		rangeRe := regexp.MustCompile(`^(\d+)-(\d+)$`)
		if m := rangeRe.FindStringSubmatch(text); m != nil {
			a, _ := strconv.Atoi(m[1])
			b, _ := strconv.Atoi(m[2])
			if b < a {
				return nil, fmt.Errorf("NPU 卡号范围无效：%s", text)
			}
			if b-a > 255 {
				return nil, fmt.Errorf("NPU 卡号范围过大：%s", text)
			}
			for i := a; i <= b; i++ {
				push(strconv.Itoa(i))
			}
			continue
		}
		if len([]rune(text)) > 32 {
			return nil, fmt.Errorf("NPU 卡号过长：%s", text)
		}
		push(text)
	}
	return out, nil
}
