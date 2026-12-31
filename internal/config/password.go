package config

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// 密码强度要求：长度 8-128，且必须同时包含大写字母、小写字母、数字、特殊字符四个要素，
// 禁止包含空白或控制字符。
const (
	PasswordMinLen = 8
	PasswordMaxLen = 128
)

// CheckPasswordStrength 密码强度检测：返回是否通过、逐条中文错误与汇总消息。
func CheckPasswordStrength(password string) (bool, []string, string) {
	errorsList := []string{}
	runes := []rune(password)
	if utf8.RuneCountInString(password) < PasswordMinLen {
		errorsList = append(errorsList, "长度至少 8 位")
	}
	if len(runes) > PasswordMaxLen {
		errorsList = append(errorsList, "长度不能超过 128 位")
	}
	hasUpper, hasLower, hasDigit, hasSpecial := false, false, false, false
	hasBad := false
	for _, r := range password {
		if unicode.IsSpace(r) || r < 32 || r == 127 {
			hasBad = true
		}
		switch {
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= '0' && r <= '9':
			hasDigit = true
		case (r >= 0x21 && r <= 0x2f) || (r >= 0x3a && r <= 0x40) || (r >= 0x5b && r <= 0x60) || (r >= 0x7b && r <= 0x7e):
			hasSpecial = true
		}
	}
	if hasBad {
		errorsList = append(errorsList, "不能包含空白或控制字符")
	}
	if !hasUpper {
		errorsList = append(errorsList, "缺少大写字母（A-Z）")
	}
	if !hasLower {
		errorsList = append(errorsList, "缺少小写字母（a-z）")
	}
	if !hasDigit {
		errorsList = append(errorsList, "缺少数字（0-9）")
	}
	if !hasSpecial {
		errorsList = append(errorsList, "缺少特殊字符（如 !@#$%^&* 等符号）")
	}
	if len(errorsList) > 0 {
		return false, errorsList, "密码强度不足：" + strings.Join(errorsList, "、")
	}
	return true, nil, ""
}
