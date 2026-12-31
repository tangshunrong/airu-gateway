package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Secret references allow configuration values to be sourced from environment variables or files:
//
//	${ENV:NAME}          -> environment variable NAME (error if unset)
//	${ENV:NAME:-default} -> environment variable NAME or default when unset/empty
//	${FILE:/path/file}   -> file contents with trailing newlines stripped (relative paths resolve to the config dir)
//
// References are resolved recursively in string values after JSON decoding and before secret decryption/normalization.
var secretRefRe = regexp.MustCompile(`\$\{(ENV|FILE):([^}]+)\}`)

func resolveSecretString(s, baseDir string, depth int) (string, error) {
	if depth > 4 || !strings.Contains(s, "${") {
		return s, nil
	}
	var firstErr error
	out := secretRefRe.ReplaceAllStringFunc(s, func(match string) string {
		if firstErr != nil {
			return match
		}
		m := secretRefRe.FindStringSubmatch(match)
		if len(m) != 3 {
			return match
		}
		kind, arg := m[1], m[2]
		switch kind {
		case "ENV":
			name := arg
			def := ""
			hasDef := false
			if idx := strings.Index(arg, ":-"); idx >= 0 {
				name, def, hasDef = arg[:idx], arg[idx+2:], true
			}
			name = strings.TrimSpace(name)
			if name == "" || strings.ContainsAny(name, " \t\r\n") {
				firstErr = fmt.Errorf("无效的环境变量引用：%s", match)
				return match
			}
			if v, ok := os.LookupEnv(name); ok && v != "" {
				return v
			}
			if hasDef {
				return def
			}
			firstErr = fmt.Errorf("配置引用的环境变量 %s 未设置", name)
			return match
		case "FILE":
			p := strings.TrimSpace(arg)
			if p == "" {
				firstErr = fmt.Errorf("无效的文件引用：%s", match)
				return match
			}
			if !filepath.IsAbs(p) && baseDir != "" {
				p = filepath.Join(baseDir, p)
			}
			data, err := os.ReadFile(p)
			if err != nil {
				firstErr = fmt.Errorf("读取配置引用的密钥文件失败（%s）：%v", p, err)
				return match
			}
			return strings.TrimRight(string(data), "\r\n")
		}
		return match
	})
	if firstErr != nil {
		return "", firstErr
	}
	if out != s && strings.Contains(out, "${") {
		return resolveSecretString(out, baseDir, depth+1)
	}
	return out, nil
}

func resolveSecretRefsValue(v any, baseDir string, depth int) (any, error) {
	switch x := v.(type) {
	case string:
		return resolveSecretString(x, baseDir, depth)
	case map[string]any:
		for k, val := range x {
			out, err := resolveSecretRefsValue(val, baseDir, depth)
			if err != nil {
				return nil, fmt.Errorf("%s：%v", k, err)
			}
			x[k] = out
		}
		return x, nil
	case []any:
		for i, val := range x {
			out, err := resolveSecretRefsValue(val, baseDir, depth)
			if err != nil {
				return nil, fmt.Errorf("[%d]：%v", i, err)
			}
			x[i] = out
		}
		return x, nil
	default:
		return v, nil
	}
}

func resolveSecretRefs(raw any, baseDir string) error {
	_, err := resolveSecretRefsValue(raw, baseDir, 0)
	return err
}
