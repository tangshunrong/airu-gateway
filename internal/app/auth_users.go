package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// LocalUserView is the sanitized representation of an auth account returned by user-management APIs.
type LocalUserView struct {
	Username    string   `json:"username"`
	Role        string   `json:"role"`
	RoleLabel   string   `json:"roleLabel"`
	Org         string   `json:"org,omitempty"`
	Permissions []string `json:"permissions"`
	Disabled    bool     `json:"disabled,omitempty"`
	Builtin     bool     `json:"builtin,omitempty"`
	Local       bool     `json:"local,omitempty"`
	MFAEnabled  bool     `json:"mfaEnabled"`
	UpdatedAt   int64    `json:"updatedAt,omitempty"`
}

// LocalUserInput is used to create or update a local user.
type LocalUserInput struct {
	Username    string   `json:"username"`
	Password    string   `json:"password,omitempty"`
	Role        string   `json:"role,omitempty"`
	Org         string   `json:"org,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	Disabled    bool     `json:"disabled,omitempty"`
}

func validateUsername(u string) error {
	if u == "" || len([]rune(u)) > 64 {
		return errors.New("用户名长度应为 1-64 个字符")
	}
	if strings.ContainsAny(u, " \t\r\n") {
		return errors.New("用户名不能包含空白或控制字符")
	}
	return nil
}

func (a *AuthManager) ListUsers() []LocalUserView {
	if a == nil {
		return []LocalUserView{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]LocalUserView, 0, len(a.accounts))
	for i := range a.accounts {
		acc := &a.accounts[i]
		if acc.external {
			continue
		}
		out = append(out, LocalUserView{
			Username: acc.username, Role: acc.role, RoleLabel: roleLabelZh(acc.role), Org: acc.org,
			Permissions: append([]string(nil), acc.permissions...), Disabled: acc.disabled,
			Builtin: acc.builtin, Local: acc.local, MFAEnabled: acc.mfaEnabled, UpdatedAt: acc.updatedAt,
		})
	}
	return out
}

func (a *AuthManager) setAccountPasswordLocked(acc *authAccount, password string) error {
	okStrength, errs, msg := CheckPasswordStrength(password)
	if !okStrength {
		if msg == "" && len(errs) > 0 {
			msg = strings.Join(errs, "；")
		}
		return errors.New(msg)
	}
	saltBytes := make([]byte, 16)
	if _, err := rand.Read(saltBytes); err != nil {
		return errors.New("生成随机盐失败")
	}
	salt := hex.EncodeToString(saltBytes)
	iters := int64(PasswordPBKDF2Iterations)
	acc.password = ""
	acc.salt = salt
	acc.iterations = iters
	acc.hash = pbkdf2HashHex(password, salt, iters)
	acc.isDefault = false
	acc.updatedAt = time.Now().UnixMilli()
	return nil
}

func (a *AuthManager) CreateLocalUser(in LocalUserInput) (LocalUserView, error) {
	if a == nil {
		return LocalUserView{}, errors.New("用户模块未初始化")
	}
	uname := strings.TrimSpace(in.Username)
	if err := validateUsername(uname); err != nil {
		return LocalUserView{}, err
	}
	role := normalizeLocalRole(in.Role)
	if in.Role == "" {
		return LocalUserView{}, errors.New("请指定角色（viewer/admin/org_admin/superuser）")
	}
	rawRole := strings.ToLower(strings.TrimSpace(in.Role))
	if rawRole != RoleViewer && rawRole != RoleAdmin && rawRole != RoleOrgAdmin && rawRole != RoleSuperuser && rawRole != "super" {
		return LocalUserView{}, errors.New("角色必须是 viewer/admin/org_admin/superuser")
	}
	perms, perr := validatePermissionList(in.Permissions)
	if perr != "" {
		return LocalUserView{}, errors.New(perr)
	}
	org := strings.TrimSpace(in.Org)
	if len([]rune(org)) > 100 || strings.ContainsAny(org, "\r\n\t") {
		return LocalUserView{}, errors.New("组织名称无效（最长 100 字符且不能包含控制字符）")
	}
	if org != "" && role == RoleSuperuser {
		return LocalUserView{}, errors.New("超级用户不能绑定到单一组织")
	}
	if in.Password == "" {
		return LocalUserView{}, errors.New("请设置初始密码")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.accounts {
		if a.accounts[i].username == uname {
			return LocalUserView{}, errors.New("用户名已存在")
		}
	}
	acc := authAccount{
		username: uname, role: role, local: true, disabled: in.Disabled, permissions: perms, org: org,
	}
	if err := a.setAccountPasswordLocked(&acc, in.Password); err != nil {
		return LocalUserView{}, err
	}
	a.accounts = append(a.accounts, acc)
	if err := a.saveState(); err != nil {
		a.accounts = a.accounts[:len(a.accounts)-1]
		return LocalUserView{}, fmt.Errorf("保存用户失败：%v", err)
	}
	return LocalUserView{
		Username: acc.username, Role: acc.role, RoleLabel: roleLabelZh(acc.role), Org: acc.org,
		Permissions: append([]string(nil), acc.permissions...), Disabled: acc.disabled, Local: true, MFAEnabled: acc.mfaEnabled, UpdatedAt: acc.updatedAt,
	}, nil
}

func (a *AuthManager) UpdateLocalUser(username string, in LocalUserInput) (LocalUserView, error) {
	if a == nil {
		return LocalUserView{}, errors.New("用户模块未初始化")
	}
	uname := strings.TrimSpace(username)
	a.mu.Lock()
	defer a.mu.Unlock()
	acc := a.findLocalSessionAccountLocked(uname)
	if acc == nil {
		return LocalUserView{}, errors.New("用户不存在")
	}
	if acc.builtin {
		// Built-in accounts only support MFA reset / password change through their own flows.
		return LocalUserView{}, errors.New("内置账号请使用「修改密码」或 MFA 管理")
	}
	prev := *acc
	if strings.TrimSpace(in.Role) != "" {
		rawRole := strings.ToLower(strings.TrimSpace(in.Role))
		if rawRole != RoleViewer && rawRole != RoleAdmin && rawRole != RoleOrgAdmin && rawRole != RoleSuperuser && rawRole != "super" {
			return LocalUserView{}, errors.New("角色必须是 viewer/admin/org_admin/superuser")
		}
		role := normalizeLocalRole(rawRole)
		org := strings.TrimSpace(in.Org)
		if org == "" {
			org = acc.org
		}
		if org != "" && role == RoleSuperuser {
			return LocalUserView{}, errors.New("超级用户不能绑定到单一组织")
		}
		if role == RoleOrgAdmin && org == "" {
			return LocalUserView{}, errors.New("租户管理员（org_admin）必须绑定组织 org")
		}
		acc.role = role
		acc.org = org
	}
	if len(in.Org) > 0 && strings.TrimSpace(in.Role) == "" {
		org := strings.TrimSpace(in.Org)
		if org != "" && acc.role == RoleSuperuser {
			return LocalUserView{}, errors.New("超级用户不能绑定到单一组织")
		}
		acc.org = org
	}
	if len([]rune(acc.org)) > 100 || strings.ContainsAny(acc.org, "\r\n\t") {
		*acc = prev
		return LocalUserView{}, errors.New("组织名称无效（最长 100 字符且不能包含控制字符）")
	}
	if acc.role == RoleOrgAdmin && acc.org == "" {
		*acc = prev
		return LocalUserView{}, errors.New("租户管理员（org_admin）必须绑定组织 org")
	}
	if in.Permissions != nil {
		perms, perr := validatePermissionList(in.Permissions)
		if perr != "" {
			*acc = prev
			return LocalUserView{}, errors.New(perr)
		}
		acc.permissions = perms
	}
	if strings.TrimSpace(in.Password) != "" {
		if err := a.setAccountPasswordLocked(acc, in.Password); err != nil {
			*acc = prev
			return LocalUserView{}, err
		}
	}
	acc.disabled = in.Disabled
	if err := a.saveState(); err != nil {
		*acc = prev
		return LocalUserView{}, fmt.Errorf("保存用户失败：%v", err)
	}
	if acc.disabled {
		for key, sess := range a.sessions {
			if sess != nil && sess.username == acc.username {
				delete(a.sessions, key)
			}
		}
		if a.shared != nil {
			sharedDeleteUserSessions(a.shared, acc.username)
		}
	}
	return LocalUserView{
		Username: acc.username, Role: acc.role, RoleLabel: roleLabelZh(acc.role), Org: acc.org,
		Permissions: append([]string(nil), acc.permissions...), Disabled: acc.disabled, Local: true, MFAEnabled: acc.mfaEnabled, UpdatedAt: acc.updatedAt,
	}, nil
}

func (a *AuthManager) DeleteLocalUser(username string) error {
	if a == nil {
		return errors.New("用户模块未初始化")
	}
	uname := strings.TrimSpace(username)
	a.mu.Lock()
	defer a.mu.Unlock()
	idx := -1
	for i := range a.accounts {
		if a.accounts[i].username == uname {
			if a.accounts[i].builtin {
				return errors.New("不能删除内置账号")
			}
			idx = i
			break
		}
	}
	if idx < 0 {
		return errors.New("用户不存在")
	}
	removed := a.accounts[idx]
	a.accounts = append(a.accounts[:idx], a.accounts[idx+1:]...)
	if err := a.saveState(); err != nil {
		a.accounts = append(a.accounts, removed)
		return fmt.Errorf("保存用户失败：%v", err)
	}
	for key, sess := range a.sessions {
		if sess != nil && sess.username == uname {
			delete(a.sessions, key)
		}
	}
	if a.shared != nil {
		sharedDeleteUserSessions(a.shared, uname)
	}
	delete(a.mfaPending, uname)
	return nil
}

// Rekey rewrites auth-state.json with the active primary encryption codec (including MFA secrets).
func (a *AuthManager) Rekey() (int, error) {
	if a == nil || a.statePath == "" {
		return 0, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := os.Stat(a.statePath); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	count := 0
	for i := range a.accounts {
		if !a.accounts[i].external {
			count++
		}
	}
	if err := a.saveState(); err != nil {
		return 0, fmt.Errorf("重新加密 auth-state.json 失败：%v", err)
	}
	return count, nil
}

// RekeyAuthState loads auth-state.json with the active key ring and saves it with the primary codec.
func RekeyAuthState(dataDir string) (int, error) {
	if strings.TrimSpace(dataDir) == "" {
		return 0, nil
	}
	path := dataDir + string(os.PathSeparator) + AuthStateFile
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	am := NewAuthManager(Options{DataDir: dataDir})
	return am.Rekey()
}

// InviteInput creates a one-time invitation for a local user account.
type InviteInput struct {
	Role        string   `json:"role"`
	Org         string   `json:"org,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	TTLHours    int      `json:"ttlHours,omitempty"`
}

// InviteView is the sanitized invitation representation returned by APIs.
type InviteView struct {
	ID          string   `json:"id"`
	Role        string   `json:"role"`
	RoleLabel   string   `json:"roleLabel"`
	Org         string   `json:"org,omitempty"`
	Permissions []string `json:"permissions"`
	CreatedBy   string   `json:"createdBy,omitempty"`
	CreatedAt   int64    `json:"createdAt"`
	ExpiresAt   int64    `json:"expiresAt"`
	Expired     bool     `json:"expired,omitempty"`
}

func inviteView(iv *authInvite, now int64) InviteView {
	return InviteView{
		ID: iv.ID, Role: iv.Role, RoleLabel: roleLabelZh(iv.Role), Org: iv.Org,
		Permissions: append([]string(nil), iv.Permissions...), CreatedBy: iv.CreatedBy,
		CreatedAt: iv.CreatedAt, ExpiresAt: iv.ExpiresAt, Expired: now >= iv.ExpiresAt,
	}
}

func inviteTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (a *AuthManager) pruneInvitesLocked(now int64) bool {
	changed := false
	for id, iv := range a.invites {
		if iv == nil || now >= iv.ExpiresAt {
			delete(a.invites, id)
			changed = true
		}
	}
	return changed
}

func validateInviteRoleOrg(roleRaw, org string) (string, error) {
	rawRole := strings.ToLower(strings.TrimSpace(roleRaw))
	if rawRole == "" {
		return "", errors.New("请指定角色（viewer/admin/org_admin/superuser）")
	}
	if rawRole != RoleViewer && rawRole != RoleAdmin && rawRole != RoleOrgAdmin && rawRole != RoleSuperuser && rawRole != "super" {
		return "", errors.New("角色必须是 viewer/admin/org_admin/superuser")
	}
	role := normalizeLocalRole(rawRole)
	if len([]rune(org)) > 100 || strings.ContainsAny(org, "\r\n\t") {
		return "", errors.New("组织名称无效（最长 100 字符且不能包含控制字符）")
	}
	if org != "" && role == RoleSuperuser {
		return "", errors.New("超级用户不能绑定到单一组织")
	}
	if role == RoleOrgAdmin && org == "" {
		return "", errors.New("租户管理员（org_admin）必须绑定组织 org")
	}
	return role, nil
}

// CreateInvite issues a one-time invitation token (returned once) with the given role/org/permissions.
func (a *AuthManager) CreateInvite(in InviteInput, createdBy string) (InviteView, string, error) {
	if a == nil {
		return InviteView{}, "", errors.New("用户模块未初始化")
	}
	org := strings.TrimSpace(in.Org)
	role, err := validateInviteRoleOrg(in.Role, org)
	if err != nil {
		return InviteView{}, "", err
	}
	perms, perr := validatePermissionList(in.Permissions)
	if perr != "" {
		return InviteView{}, "", errors.New(perr)
	}
	ttl := in.TTLHours
	if ttl <= 0 {
		ttl = 72
	}
	if ttl < 1 {
		ttl = 1
	}
	if ttl > 720 {
		ttl = 720
	}
	now := time.Now().UnixMilli()
	exp := now + int64(ttl)*3600*1000
	token := randomHexBytesLocal(32)
	id := "inv-" + randomHexBytesLocal(8)
	iv := &authInvite{ID: id, TokenHash: inviteTokenHash(token), Role: role, Org: org, Permissions: perms, CreatedBy: strings.TrimSpace(createdBy), CreatedAt: now, ExpiresAt: exp}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.invites == nil {
		a.invites = map[string]*authInvite{}
	}
	a.pruneInvitesLocked(now)
	a.invites[id] = iv
	if err := a.saveState(); err != nil {
		delete(a.invites, id)
		return InviteView{}, "", fmt.Errorf("保存邀请失败：%v", err)
	}
	return inviteView(iv, now), token, nil
}

func (a *AuthManager) ListInvites() []InviteView {
	if a == nil {
		return []InviteView{}
	}
	now := time.Now().UnixMilli()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pruneInvitesLocked(now) {
		_ = a.saveState()
	}
	out := make([]InviteView, 0, len(a.invites))
	for _, iv := range a.invites {
		if iv != nil {
			out = append(out, inviteView(iv, now))
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].CreatedAt > out[j-1].CreatedAt; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func (a *AuthManager) RevokeInvite(id string) error {
	if a == nil {
		return errors.New("用户模块未初始化")
	}
	id = strings.TrimSpace(id)
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.invites[id]; !ok {
		return errors.New("邀请不存在或已失效")
	}
	delete(a.invites, id)
	if err := a.saveState(); err != nil {
		return fmt.Errorf("保存邀请失败：%v", err)
	}
	return nil
}

func (a *AuthManager) GetInvite(token string) (InviteView, error) {
	if a == nil {
		return InviteView{}, errors.New("用户模块未初始化")
	}
	hash := inviteTokenHash(strings.TrimSpace(token))
	now := time.Now().UnixMilli()
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, iv := range a.invites {
		if iv == nil {
			continue
		}
		if now >= iv.ExpiresAt {
			delete(a.invites, id)
			_ = a.saveState()
			continue
		}
		if iv.TokenHash == hash {
			return inviteView(iv, now), nil
		}
	}
	return InviteView{}, errors.New("邀请链接无效或已过期")
}

// AcceptInvite consumes an invitation and creates the invited local user.
func (a *AuthManager) AcceptInvite(token, username, password string) (LocalUserView, error) {
	if a == nil {
		return LocalUserView{}, errors.New("用户模块未初始化")
	}
	uname := strings.TrimSpace(username)
	if err := validateUsername(uname); err != nil {
		return LocalUserView{}, err
	}
	hash := inviteTokenHash(strings.TrimSpace(token))
	now := time.Now().UnixMilli()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneInvitesLocked(now)
	var invite *authInvite
	var inviteID string
	for id, iv := range a.invites {
		if iv != nil && iv.TokenHash == hash {
			invite = iv
			inviteID = id
			break
		}
	}
	if invite == nil || now >= invite.ExpiresAt {
		return LocalUserView{}, errors.New("邀请链接无效或已过期")
	}
	for i := range a.accounts {
		if a.accounts[i].username == uname {
			return LocalUserView{}, errors.New("用户名已存在")
		}
	}
	if password == "" {
		return LocalUserView{}, errors.New("请设置密码")
	}
	acc := authAccount{username: uname, role: invite.Role, local: true, permissions: append([]string(nil), invite.Permissions...), org: invite.Org}
	if err := a.setAccountPasswordLocked(&acc, password); err != nil {
		return LocalUserView{}, err
	}
	a.accounts = append(a.accounts, acc)
	delete(a.invites, inviteID)
	if err := a.saveState(); err != nil {
		a.accounts = a.accounts[:len(a.accounts)-1]
		a.invites[inviteID] = invite
		return LocalUserView{}, fmt.Errorf("保存用户失败：%v", err)
	}
	return LocalUserView{
		Username: acc.username, Role: acc.role, RoleLabel: roleLabelZh(acc.role), Org: acc.org,
		Permissions: append([]string(nil), acc.permissions...), Disabled: acc.disabled, Local: true, MFAEnabled: acc.mfaEnabled, UpdatedAt: acc.updatedAt,
	}, nil
}
