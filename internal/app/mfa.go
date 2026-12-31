package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const mfaPeriodMs = 30 * 1000

const base32Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"

func base32NoPadEncode(b []byte) string {
	var out strings.Builder
	var buf uint32
	bits := 0
	for _, x := range b {
		buf = buf<<8 | uint32(x)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out.WriteByte(base32Alphabet[(buf>>uint(bits))&31])
		}
	}
	if bits > 0 {
		out.WriteByte(base32Alphabet[(buf<<uint(5-bits))&31])
	}
	return out.String()
}

func base32NoPadDecode(s string) ([]byte, error) {
	s = strings.ToUpper(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(s), " ", ""), "="))
	var out []byte
	var buf uint32
	bits := 0
	for i := 0; i < len(s); i++ {
		idx := strings.IndexByte(base32Alphabet, s[i])
		if idx < 0 {
			return nil, errors.New("无效的 base32 字符")
		}
		buf = buf<<5 | uint32(idx)
		bits += 5
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(buf>>uint(bits)))
		}
	}
	if len(out) == 0 {
		return nil, errors.New("base32 数据为空")
	}
	return out, nil
}

func generateTOTPSecret() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base32NoPadEncode(b), nil
}

func totpCodeAt(secret string, step int64) (string, error) {
	key, err := base32NoPadDecode(secret)
	if err != nil {
		return "", errors.New("无效的 TOTP 密钥")
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (int(sum[offset]&0x7f)<<24 | int(sum[offset+1])<<16 | int(sum[offset+2])<<8 | int(sum[offset+3])) % 1000000
	return fmt.Sprintf("%06d", code), nil
}

func normalizeTOTPCode(code string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(code) {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func totpVerifyAt(secret, code string, nowMs int64) (int64, bool) {
	digits := normalizeTOTPCode(code)
	if len(digits) != 6 || secret == "" {
		return 0, false
	}
	step := nowMs / mfaPeriodMs
	for _, delta := range []int64{0, -1, 1} {
		stepTry := step + delta
		if stepTry < 0 {
			continue
		}
		want, err := totpCodeAt(secret, stepTry)
		if err != nil {
			return 0, false
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(digits)) == 1 {
			return stepTry, true
		}
	}
	return 0, false
}

func normalizeRecoveryCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(code)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hashRecoveryCode(code string) string {
	sum := sha256.Sum256([]byte("airu-mfa-recovery:" + normalizeRecoveryCode(code)))
	return hex.EncodeToString(sum[:])
}

func generateRecoveryCodes(n int) ([]string, []string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	plain := make([]string, 0, n)
	hashed := make([]string, 0, n)
	for i := 0; i < n; i++ {
		b := make([]byte, 8)
		if _, err := rand.Read(b); err != nil {
			return nil, nil, err
		}
		var sb strings.Builder
		for j := 0; j < 8; j++ {
			if j == 4 {
				sb.WriteByte('-')
			}
			sb.WriteByte(alphabet[int(b[j])%len(alphabet)])
		}
		code := sb.String()
		plain = append(plain, code)
		hashed = append(hashed, hashRecoveryCode(code))
	}
	return plain, hashed, nil
}

// verifyMFALocked validates a TOTP code or single-use recovery code. Caller must hold a.mu.
func (a *AuthManager) verifyMFALocked(acc *authAccount, code string, nowMs int64) bool {
	if acc == nil || !acc.mfaEnabled {
		return false
	}
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return false
	}
	// Recovery codes contain letters (or dashes); TOTP codes are 6 digits.
	if normalizeTOTPCode(trimmed) != trimmed || len(trimmed) != 6 {
		h := hashRecoveryCode(trimmed)
		for i, stored := range acc.mfaRecovery {
			if len(stored) == len(h) && subtle.ConstantTimeCompare([]byte(stored), []byte(h)) == 1 {
				acc.mfaRecovery = append(append([]string(nil), acc.mfaRecovery[:i]...), acc.mfaRecovery[i+1:]...)
				_ = a.saveState()
				return true
			}
		}
		return false
	}
	if acc.mfaSecret == "" {
		return false
	}
	step, ok := totpVerifyAt(acc.mfaSecret, trimmed, nowMs)
	if !ok {
		return false
	}
	if step < acc.mfaLastStep {
		return false
	}
	acc.mfaLastStep = step
	return true
}

func (a *AuthManager) findLocalSessionAccountLocked(username string) *authAccount {
	for i := range a.accounts {
		acc := &a.accounts[i]
		if !acc.external && acc.username == username {
			return acc
		}
	}
	return nil
}

// MFAStatus returns (enabled, pendingSetup).
func (a *AuthManager) MFAStatus(id AuthIdentity) (bool, bool) {
	if a == nil {
		return false, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	acc := a.findLocalSessionAccountLocked(id.Username)
	if acc == nil {
		return false, false
	}
	_, pending := a.mfaPending[id.Username]
	return acc.mfaEnabled, pending
}

// BeginMFASetup generates a pending TOTP secret and otpauth URI (not enabled until EnableMFA with a valid code).
func (a *AuthManager) BeginMFASetup(id AuthIdentity) (secret, otpauthURL string, err error) {
	if a == nil || id.Via != "session" {
		return "", "", errors.New("需要通过账号密码登录的会话才能设置 MFA")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	acc := a.findLocalSessionAccountLocked(id.Username)
	if acc == nil {
		return "", "", errors.New("账号不存在或为外部身份")
	}
	if acc.mfaEnabled {
		return "", "", errors.New("该账号已启用 MFA")
	}
	secret, err = generateTOTPSecret()
	if err != nil {
		return "", "", errors.New("生成 TOTP 密钥失败")
	}
	a.mfaPending[id.Username] = secret
	label := url.PathEscape(a.mfaIssuer + ":" + acc.username)
	otpauthURL = fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=%s&algorithm=SHA1&digits=6&period=30", label, secret, url.QueryEscape(a.mfaIssuer))
	return secret, otpauthURL, nil
}

// EnableMFA verifies a code against the pending secret, enables MFA and returns one-time recovery codes.
func (a *AuthManager) EnableMFA(id AuthIdentity, code string) ([]string, error) {
	if a == nil || id.Via != "session" {
		return nil, errors.New("需要通过账号密码登录的会话才能启用 MFA")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	acc := a.findLocalSessionAccountLocked(id.Username)
	if acc == nil {
		return nil, errors.New("账号不存在")
	}
	if acc.mfaEnabled {
		return nil, errors.New("该账号已启用 MFA")
	}
	secret := a.mfaPending[id.Username]
	if secret == "" {
		return nil, errors.New("请先调用 MFA 设置获取密钥")
	}
	if _, ok := totpVerifyAt(secret, code, time.Now().UnixMilli()); !ok {
		return nil, errors.New("动态验证码不正确，请检查手机时间并重试")
	}
	plain, hashed, err := generateRecoveryCodes(8)
	if err != nil {
		return nil, errors.New("生成恢复码失败")
	}
	prevEnabled, prevSecret, prevRecovery := acc.mfaEnabled, acc.mfaSecret, append([]string(nil), acc.mfaRecovery...)
	acc.mfaEnabled = true
	acc.mfaSecret = secret
	acc.mfaRecovery = hashed
	acc.mfaLastStep = 0
	delete(a.mfaPending, id.Username)
	if err := a.saveState(); err != nil {
		acc.mfaEnabled, acc.mfaSecret, acc.mfaRecovery = prevEnabled, prevSecret, prevRecovery
		return nil, fmt.Errorf("保存 MFA 状态失败：%v", err)
	}
	return plain, nil
}

// DisableMFA disables MFA after verifying the account password and a current TOTP/recovery code.
func (a *AuthManager) DisableMFA(id AuthIdentity, password, code string) error {
	if a == nil || id.Via != "session" {
		return errors.New("需要通过账号密码登录的会话才能关闭 MFA")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	acc := a.findLocalSessionAccountLocked(id.Username)
	if acc == nil {
		return errors.New("账号不存在")
	}
	if !acc.mfaEnabled {
		return errors.New("该账号未启用 MFA")
	}
	if !a.verifyPassword(acc, password) {
		return errors.New("当前密码不正确")
	}
	if err := a.mfaDisableForbiddenLocked(acc); err != nil {
		return err
	}
	if !a.verifyMFALocked(acc, code, time.Now().UnixMilli()) {
		return errors.New("动态验证码或恢复码不正确")
	}
	prevEnabled, prevSecret, prevRecovery := acc.mfaEnabled, acc.mfaSecret, append([]string(nil), acc.mfaRecovery...)
	acc.mfaEnabled = false
	acc.mfaSecret = ""
	acc.mfaRecovery = nil
	acc.mfaLastStep = 0
	if err := a.saveState(); err != nil {
		acc.mfaEnabled, acc.mfaSecret, acc.mfaRecovery = prevEnabled, prevSecret, prevRecovery
		return fmt.Errorf("保存 MFA 状态失败：%v", err)
	}
	return nil
}

// ResetUserMFA clears MFA for a user (administrative recovery; does not require the old code).
func (a *AuthManager) ResetUserMFA(username string) error {
	if a == nil {
		return errors.New("用户模块未初始化")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	acc := a.findLocalSessionAccountLocked(strings.TrimSpace(username))
	if acc == nil {
		return errors.New("账号不存在")
	}
	acc.mfaEnabled = false
	acc.mfaSecret = ""
	acc.mfaRecovery = nil
	acc.mfaLastStep = 0
	delete(a.mfaPending, acc.username)
	return a.saveState()
}
