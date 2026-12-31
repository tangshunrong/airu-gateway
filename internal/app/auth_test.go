package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestAuthManagerDefaultsAndLoginGo(t *testing.T) {
	am := NewAuthManager(Options{})
	if am.adminUser != DefaultAdminUser || am.adminPassword != DefaultAdminPassword || am.superUser != DefaultSuperUser || am.superPassword != DefaultSuperPassword {
		t.Fatalf("default accounts wrong")
	}
	if am.Login("admin", "bad") != nil {
		t.Fatalf("wrong password should fail")
	}
	admin := am.Login(DefaultAdminUser, DefaultAdminPassword)
	if admin == nil || admin.Role != RoleAdmin || admin.Token == "" {
		t.Fatalf("admin login failed: %+v", admin)
	}
	super := am.Login(DefaultSuperUser, DefaultSuperPassword)
	if super == nil || super.Role != RoleSuperuser || super.Token == "" {
		t.Fatalf("superuser login failed: %+v", super)
	}
	mkReq := func(token string) *http.Request {
		r, _ := http.NewRequest("GET", "http://localhost/api/config", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return r
	}
	if id := am.Authenticate(mkReq(admin.Token)); id.Role != RoleAdmin || id.Username != DefaultAdminUser {
		t.Fatalf("admin session auth wrong: %+v", id)
	}
	if id := am.Authenticate(mkReq(super.Token)); id.Role != RoleSuperuser {
		t.Fatalf("superuser session auth wrong: %+v", id)
	}
	if !am.Logout(admin.Token) {
		t.Fatalf("logout should delete session")
	}
	if id := am.Authenticate(mkReq(admin.Token)); id.Role != RoleViewer {
		t.Fatalf("logged out token should be viewer: %+v", id)
	}
	if id := am.Authenticate(mkReq("")); id.Role != RoleViewer {
		t.Fatalf("anonymous should be viewer: %+v", id)
	}
	// 旧 admin-token 兼容为超级用户
	legacy := NewAuthManager(Options{AdminToken: "legacy-secret"})
	if id := legacy.Authenticate(mkReq("legacy-secret")); id.Role != RoleSuperuser || id.Via != "admin-token" {
		t.Fatalf("legacy admin token should be superuser: %+v", id)
	}
}

func TestGatewayPermissionsGo(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/v1/models") {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"model-a"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer up.Close()
	dir := t.TempDir()
	cfgPath := dir + "/config.json"
	cfg := config.DefaultConfig()
	cfg.Upstreams = []config.Upstream{{ID: "ua", Name: "A", BaseURL: up.URL, APIKey: "upstream-secret", Enabled: true, Weight: 1, Monitor: config.Monitor{VllmMode: "off"}}}
	cfg.Models = []config.ModelRoute{{Name: "model-a", Enabled: true, Upstreams: []string{"ua"}}}
	cfg.VIP = config.VipConfig{Enabled: true, Tokens: []string{"sk-vip-secret"}, BypassRateLimit: true, BypassTokenCaps: true, PoolPriority: true, PoolReserve: 2}
	cfg.IPBlock = config.IPBlockConfig{Enabled: true, Rules: []string{"198.51.100.0/24"}}
	cfg.LowPriorityIps = config.LowPriorityIpsConfig{Enabled: true, Rules: []string{"203.0.113.0/24"}}
	cfg.RateLimit.RpmPerKey = 100
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	g := NewGateway(Options{AuthDisabled: false, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = g.Stop("test", 0, 150*time.Millisecond) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	authH := func(token string) map[string]string {
		h := map[string]string{"Content-Type": "application/json"}
		if token != "" {
			h["Authorization"] = "Bearer " + token
		}
		return h
	}
	login := func(user, pass string) (int, map[string]any) {
		st, _, b := doHTTP(t, "POST", base+"/api/auth/login", authH(""), map[string]any{"username": user, "password": pass})
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out
	}
	getConfig := func(token string) (int, map[string]any) {
		st, _, b := doHTTP(t, "GET", base+"/api/config", authH(token), nil)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out
	}

	// 访客（未登录）：看板/只读配置公开，凭据脱敏，高级配置不可见，写操作 401
	st, _, b := doHTTP(t, "GET", base+"/api/overview", nil, nil)
	if st != 200 {
		t.Fatalf("public overview: %d %s", st, b)
	}
	st, _, b = doHTTP(t, "GET", base+"/api/logs?limit=5", nil, nil)
	if st != 200 {
		t.Fatalf("public logs: %d %s", st, b)
	}
	st, viewerCfg := getConfig("")
	if st != 200 || viewerCfg["meta"].(map[string]any)["role"] != RoleViewer {
		t.Fatalf("viewer config wrong: %d %+v", st, viewerCfg["meta"])
	}
	vcfg := viewerCfg["config"].(map[string]any)
	for _, key := range superuserOnlyConfigKeys {
		if _, ok := vcfg[key]; ok {
			t.Fatalf("viewer must not see %s", key)
		}
	}
	ups := vcfg["upstreams"].([]any)
	if ups[0].(map[string]any)["apiKey"] != "" {
		t.Fatalf("viewer config should redact upstream apiKey")
	}
	if _, ok := viewerCfg["meta"].(map[string]any)["configPath"]; ok {
		t.Fatalf("viewer meta should not expose configPath")
	}
	st, _, b = doHTTP(t, "PUT", base+"/api/config", authH(""), map[string]any{"config": vcfg})
	if st != 401 {
		t.Fatalf("anonymous PUT config should 401, got %d %s", st, b)
	}
	st, _, _ = doHTTP(t, "POST", base+"/api/datasources/test", authH(""), map[string]any{"datasource": map[string]any{"url": up.URL}})
	if st != 401 {
		t.Fatalf("anonymous datasource test should 401, got %d", st)
	}
	st, _, _ = doHTTP(t, "POST", base+"/api/reports/recordings/start", authH(""), map[string]any{"name": "x"})
	if st != 401 {
		t.Fatalf("anonymous report start should 401, got %d", st)
	}

	// 管理员：可改基础配置；看不到也不能改 VIP 等高级配置
	st, la := login(DefaultAdminUser, DefaultAdminPassword)
	if st != 200 || la["role"] != RoleAdmin || la["token"] == "" {
		t.Fatalf("admin login wrong: %d %+v", st, la)
	}
	adminToken := la["token"].(string)
	st, adminResp := getConfig(adminToken)
	if st != 200 {
		t.Fatalf("admin get config: %d", st)
	}
	ameta := adminResp["meta"].(map[string]any)
	if ameta["role"] != RoleAdmin || ameta["canEdit"] != true || ameta["canEditSuper"] != false {
		t.Fatalf("admin meta wrong: %+v", ameta)
	}
	acfg := adminResp["config"].(map[string]any)
	for _, key := range superuserOnlyConfigKeys {
		if _, ok := acfg[key]; ok {
			t.Fatalf("admin must not see %s", key)
		}
	}
	if acfg["upstreams"].([]any)[0].(map[string]any)["apiKey"] != "upstream-secret" {
		t.Fatalf("admin should manage upstream credentials")
	}
	acfg["scheduler"].(map[string]any)["maxAttempts"] = 3
	st, _, b = doHTTP(t, "PUT", base+"/api/config", authH(adminToken), map[string]any{"config": acfg})
	if st != 200 {
		t.Fatalf("admin PUT basic config: %d %s", st, b)
	}
	if g.Config().Scheduler.MaxAttempts != 3 {
		t.Fatalf("admin basic config change not applied")
	}
	if len(g.Config().VIP.Tokens) != 1 || g.Config().VIP.Tokens[0] != "sk-vip-secret" {
		t.Fatalf("admin save must preserve VIP config: %+v", g.Config().VIP.Tokens)
	}
	// 管理员尝试修改高级配置 → 403
	acfg["vip"] = map[string]any{"enabled": true, "tokens": []any{"hacked"}}
	st, _, b = doHTTP(t, "PUT", base+"/api/config", authH(adminToken), map[string]any{"config": acfg})
	if st != 403 || !strings.Contains(string(b), "超级用户") {
		t.Fatalf("admin modify vip should 403: %d %s", st, b)
	}
	delete(acfg, "vip")
	acfg["ipBlock"] = map[string]any{"enabled": false, "rules": []any{}}
	st, _, _ = doHTTP(t, "PUT", base+"/api/config", authH(adminToken), map[string]any{"config": acfg})
	if st != 403 {
		t.Fatalf("admin modify ipBlock should 403, got %d", st)
	}
	delete(acfg, "ipBlock")
	// 管理员可操作测试接口与报表记录
	st, _, b = doHTTP(t, "POST", base+"/api/upstreams/test", authH(adminToken), map[string]any{"baseUrl": up.URL})
	if st != 200 || !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("admin upstream test: %d %s", st, b)
	}
	st, _, b = doHTTP(t, "POST", base+"/api/reports/recordings/start", authH(adminToken), map[string]any{"name": "perm"})
	if st != 200 {
		t.Fatalf("admin report start: %d %s", st, b)
	}
	// 登出后旧令牌按访客处理
	st, _, _ = doHTTP(t, "POST", base+"/api/auth/logout", authH(adminToken), map[string]any{})
	if st != 200 {
		t.Fatalf("logout: %d", st)
	}
	st, afterLogout := getConfig(adminToken)
	if st != 200 || afterLogout["meta"].(map[string]any)["role"] != RoleViewer {
		t.Fatalf("logged out admin token should be viewer: %d %+v", st, afterLogout["meta"])
	}
	st, _, _ = doHTTP(t, "PUT", base+"/api/config", authH(adminToken), map[string]any{"config": acfg})
	if st != 401 {
		t.Fatalf("logged out admin PUT should 401, got %d", st)
	}

	// 超级用户：可见并可修改 VIP / IP 屏蔽 / 低优先级 / 限流限额
	st, ls := login(DefaultSuperUser, DefaultSuperPassword)
	if st != 200 || ls["role"] != RoleSuperuser {
		t.Fatalf("superuser login wrong: %d %+v", st, ls)
	}
	superToken := ls["token"].(string)
	st, sresp := getConfig(superToken)
	if st != 200 || sresp["meta"].(map[string]any)["canEditSuper"] != true {
		t.Fatalf("superuser config meta wrong: %d %+v", st, sresp["meta"])
	}
	scfg := sresp["config"].(map[string]any)
	vipMap := scfg["vip"].(map[string]any)
	vipMap["tokens"] = []any{"sk-vip-new"}
	scfg["lowPriorityIps"] = map[string]any{"enabled": true, "rules": []any{"203.0.114.0/24"}}
	scfg["ipBlock"] = map[string]any{"enabled": false, "rules": []any{}}
	scfg["rateLimit"].(map[string]any)["rpmPerKey"] = 200
	st, _, b = doHTTP(t, "PUT", base+"/api/config", authH(superToken), map[string]any{"config": scfg})
	if st != 200 {
		t.Fatalf("superuser PUT config: %d %s", st, b)
	}
	if len(g.Config().VIP.Tokens) != 1 || g.Config().VIP.Tokens[0] != "sk-vip-new" || g.Config().RateLimit.RpmPerKey != 200 {
		t.Fatalf("superuser config change not applied")
	}
	if len(g.Config().LowPriorityIps.Rules) != 1 || g.Config().LowPriorityIps.Rules[0] != "203.0.114.0/24" {
		t.Fatalf("superuser lowPriorityIps change not applied")
	}
}

func TestPasswordStrengthAndChangePasswordGo(t *testing.T) {
	check := func(pw string, wantOK bool, wantSub string) {
		ok, errs, msg := CheckPasswordStrength(pw)
		if ok != wantOK {
			t.Fatalf("CheckPasswordStrength(%q) ok=%v want %v errs=%v msg=%q", pw, ok, wantOK, errs, msg)
		}
		if wantSub != "" && !strings.Contains(strings.Join(errs, "；"), wantSub) {
			t.Fatalf("CheckPasswordStrength(%q) missing %q: %v", pw, wantSub, errs)
		}
	}
	check("Abcdef1!", true, "")
	check("Aa1!aaaa", true, "")
	check("abcdef1!", false, "大写字母")
	check("ABCDEF1!", false, "小写字母")
	check("Abcdefg!", false, "数字")
	check("Abcdefg1", false, "特殊字符")
	check("Abc1!", false, "长度至少 8 位")
	check("Abc 1!xx", false, "空白或控制字符")
	check("A1!"+strings.Repeat("a", 126), false, "不能超过 128 位")

	dir := t.TempDir()
	cfgPath := dir + "/config.json"
	cfg := config.DefaultConfig()
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	g := NewGateway(Options{AuthDisabled: false, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = g.Stop("test", 0, 150*time.Millisecond) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	authH := func(token string) map[string]string {
		h := map[string]string{"Content-Type": "application/json"}
		if token != "" {
			h["Authorization"] = "Bearer " + token
		}
		return h
	}
	post := func(path string, body map[string]any, token string) (int, map[string]any) {
		st, _, b := doHTTP(t, "POST", base+path, authH(token), body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out
	}
	getConfigRole := func(token string) string {
		st, _, b := doHTTP(t, "GET", base+"/api/config", authH(token), nil)
		if st != 200 {
			return fmt.Sprintf("http=%d", st)
		}
		var out struct {
			Meta map[string]any `json:"meta"`
		}
		_ = json.Unmarshal(b, &out)
		r, _ := out.Meta["role"].(string)
		return r
	}

	st, login := post("/api/auth/login", map[string]any{"username": DefaultAdminUser, "password": DefaultAdminPassword}, "")
	if st != 200 || login["token"] == "" {
		t.Fatalf("admin login: %d %+v", st, login)
	}
	tok1 := login["token"].(string)
	// 未登录改密 → 401
	st, _ = post("/api/auth/change-password", map[string]any{"oldPassword": DefaultAdminPassword, "newPassword": "Admin@NewPass123!"}, "")
	if st != 401 {
		t.Fatalf("anonymous change password should 401, got %d", st)
	}
	// 旧密码错误
	st, out := post("/api/auth/change-password", map[string]any{"oldPassword": "Wrong@123456", "newPassword": "Admin@NewPass123!"}, tok1)
	if st != 400 || out["code"] != "wrong_password" {
		t.Fatalf("wrong old password: %d %+v", st, out)
	}
	// 弱密码（四要素缺失等）
	for _, weak := range []string{"admin@newpass123", "ADMIN@NEWPASS123", "Admin@NewPass", "AdminNewPass123", "Ab1!", "Admin @NewPass123"} {
		st, out = post("/api/auth/change-password", map[string]any{"oldPassword": DefaultAdminPassword, "newPassword": weak}, tok1)
		if st != 400 || out["code"] != "weak_password" {
			t.Fatalf("weak password %q should fail 400 weak_password: %d %+v", weak, st, out)
		}
		errs, _ := out["errors"].([]any)
		if len(errs) == 0 {
			t.Fatalf("weak password %q should return errors: %+v", weak, out)
		}
	}
	// 新旧相同
	st, out = post("/api/auth/change-password", map[string]any{"oldPassword": DefaultAdminPassword, "newPassword": DefaultAdminPassword}, tok1)
	if st != 400 || out["code"] != "same_password" {
		t.Fatalf("same password: %d %+v", st, out)
	}
	// 合法修改成功
	newPw := "Admin@NewPass123!"
	st, out = post("/api/auth/change-password", map[string]any{"oldPassword": DefaultAdminPassword, "newPassword": newPw}, tok1)
	if st != 200 || out["ok"] != true || out["role"] != RoleAdmin {
		t.Fatalf("change password failed: %d %+v", st, out)
	}
	tok2, _ := out["token"].(string)
	if tok2 == "" || tok2 == tok1 {
		t.Fatalf("expected new session token")
	}
	if role := getConfigRole(tok1); role != RoleViewer {
		t.Fatalf("old session should be invalidated after password change, got %s", role)
	}
	if role := getConfigRole(tok2); role != RoleAdmin {
		t.Fatalf("new session should be admin, got %s", role)
	}
	// 旧密码登录失败，新密码登录成功
	st, _ = post("/api/auth/login", map[string]any{"username": DefaultAdminUser, "password": DefaultAdminPassword}, "")
	if st != 401 {
		t.Fatalf("old password login should 401, got %d", st)
	}
	st, login = post("/api/auth/login", map[string]any{"username": DefaultAdminUser, "password": newPw}, "")
	if st != 200 || login["role"] != RoleAdmin {
		t.Fatalf("new password login failed: %d %+v", st, login)
	}
	// 超级用户不受影响
	st, suLogin := post("/api/auth/login", map[string]any{"username": DefaultSuperUser, "password": DefaultSuperPassword}, "")
	if st != 200 || suLogin["role"] != RoleSuperuser {
		t.Fatalf("superuser login should still work: %d %+v", st, suLogin)
	}
	// 持久化：新 AuthManager 加载同目录状态，新密码可登录、旧密码失败；文件不含明文
	stateBytes, err := os.ReadFile(dir + "/" + AuthStateFile)
	if err != nil {
		t.Fatalf("read auth-state.json: %v", err)
	}
	stateText := string(stateBytes)
	if strings.Contains(stateText, newPw) || strings.Contains(stateText, DefaultAdminPassword) {
		t.Fatalf("auth-state.json must not contain plaintext password")
	}
	am2 := NewAuthManager(Options{DataDir: dir})
	if am2.Login(DefaultAdminUser, DefaultAdminPassword) != nil {
		t.Fatalf("old password should fail after reload")
	}
	if r := am2.Login(DefaultAdminUser, newPw); r == nil || r.Role != RoleAdmin {
		t.Fatalf("new password should work after reload: %+v", r)
	}
	// 超级用户也可以修改自己的密码
	suTok := suLogin["token"].(string)
	st, out = post("/api/auth/change-password", map[string]any{"oldPassword": DefaultSuperPassword, "newPassword": "Super@NewPass123!"}, suTok)
	if st != 200 || out["role"] != RoleSuperuser {
		t.Fatalf("superuser change password failed: %d %+v", st, out)
	}
}

func TestConfigAuthDefaultsRedactionAndPrecedenceGo(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/config.json"
	base := config.DefaultConfig()
	cfgAdminPw := "CfgAdmin@Pass123"
	cfgSuperPw := "CfgSuper@Pass123"
	base.Auth = &config.AuthConfig{
		AdminUser: "admin", AdminPassword: cfgAdminPw,
		SuperUser: "superadmin", SuperPassword: cfgSuperPw,
	}
	if err := config.SaveConfigAtomic(cfgPath, base); err != nil {
		t.Fatalf("save config: %v", err)
	}
	authH := func(token string) map[string]string {
		h := map[string]string{"Content-Type": "application/json"}
		if token != "" {
			h["Authorization"] = "Bearer " + token
		}
		return h
	}
	post := func(baseURL, path string, body any, token string) (int, map[string]any) {
		st, _, b := doHTTP(t, "POST", baseURL+path, authH(token), body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out
	}
	login := func(baseURL, user, pw string) (int, map[string]any) {
		return post(baseURL, "/api/auth/login", map[string]any{"username": user, "password": pw}, "")
	}

	g := NewGateway(Options{ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	// 内置默认密码不再可用，config.json auth 中的密码生效
	if st, _ := login(baseURL, DefaultAdminUser, DefaultAdminPassword); st != 401 {
		t.Fatalf("built-in default admin password should be rejected when config auth set, got %d", st)
	}
	st, out := login(baseURL, "admin", cfgAdminPw)
	if st != 200 || out["role"] != RoleAdmin || out["token"] == "" {
		t.Fatalf("config auth admin login failed: %d %+v", st, out)
	}
	st, out = login(baseURL, "superadmin", cfgSuperPw)
	if st != 200 || out["role"] != RoleSuperuser {
		t.Fatalf("config auth superuser login failed: %d %+v", st, out)
	}
	superTok := out["token"].(string)
	// 配置接口下发时必须脱敏 auth 密码
	st, _, b := doHTTP(t, "GET", baseURL+"/api/config", authH(superTok), nil)
	if st != 200 {
		t.Fatalf("get config: %d %s", st, string(b))
	}
	var got struct {
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(b, &got)
	authView, _ := got.Config["auth"].(map[string]any)
	if authView == nil || authView["adminPassword"] != "" || authView["superPassword"] != "" {
		t.Fatalf("GET /api/config must mask auth passwords, got %+v", authView)
	}
	if authView["adminUser"] != "admin" || authView["superUser"] != "superadmin" {
		t.Fatalf("auth usernames should be visible in masked config: %+v", authView)
	}
	// 通过 API 保存（含伪造 auth 或脱敏空密码）必须保留 config.json 原 auth，不覆盖
	got.Config["scheduler"].(map[string]any)["maxAttempts"] = float64(3)
	got.Config["auth"] = map[string]any{"adminUser": "hacker", "adminPassword": "Hacked@123456", "superUser": "hacker2", "superPassword": "Hacked@Super123"}
	st, _, b = doHTTP(t, "PUT", baseURL+"/api/config", authH(superTok), map[string]any{"config": got.Config})
	if st != 200 {
		t.Fatalf("put config: %d %s", st, string(b))
	}
	raw, _ := os.ReadFile(cfgPath)
	saved, err := config.ParseConfigJSON(raw)
	if err != nil || saved.Auth == nil {
		t.Fatalf("parse saved config: %v auth=%+v", err, saved)
	}
	if saved.Auth.AdminPassword != cfgAdminPw || saved.Auth.SuperPassword != cfgSuperPw || saved.Auth.AdminUser != "admin" {
		t.Fatalf("API save must preserve config auth, got %+v", saved.Auth)
	}
	// 改密后 auth-state.json 优先于 config.json auth，重启后仍有效
	st, out = login(baseURL, "admin", cfgAdminPw)
	if st != 200 {
		t.Fatalf("admin login before change: %d", st)
	}
	uiPw := "UiChanged@Pass123"
	st, out = post(baseURL, "/api/auth/change-password", map[string]any{"oldPassword": cfgAdminPw, "newPassword": uiPw}, out["token"].(string))
	if st != 200 || out["ok"] != true {
		t.Fatalf("change password failed: %d %+v", st, out)
	}
	if err := g.Stop("test", 0, 200*time.Millisecond); err != nil {
		t.Fatalf("stop: %v", err)
	}
	g2 := NewGateway(Options{ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g2.Start(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	defer func() { _ = g2.Stop("test", 0, 200*time.Millisecond) }()
	base2 := fmt.Sprintf("http://127.0.0.1:%d", g2.ActualPort)
	if st, _ := login(base2, "admin", cfgAdminPw); st != 401 {
		t.Fatalf("auth-state.json changed password should override config auth, got %d", st)
	}
	if st, out := login(base2, "admin", uiPw); st != 200 || out["role"] != RoleAdmin {
		t.Fatalf("ui-changed password should work after restart: %d %+v", st, out)
	}
	if st, out := login(base2, "superadmin", cfgSuperPw); st != 200 || out["role"] != RoleSuperuser {
		t.Fatalf("superuser without state should still use config auth: %d %+v", st, out)
	}

	// 命令行/环境变量显式密码优先于 config.json auth；未显式指定的用户名仍可由 config auth 提供
	am := NewAuthManager(Options{AdminPassword: "Explicit@Pass123", SuperPassword: "Explicit@Super123"})
	am.ApplyConfigAuth(&config.AuthConfig{AdminUser: "cfgadmin", AdminPassword: cfgAdminPw, SuperUser: "cfgsuper", SuperPassword: cfgSuperPw})
	if r := am.Login("cfgadmin", "Explicit@Pass123"); r == nil || r.Role != RoleAdmin {
		t.Fatalf("explicit password + config username should work: %+v", r)
	}
	if am.Login("cfgadmin", cfgAdminPw) != nil {
		t.Fatalf("explicit password should override config password")
	}
	if am.Login("admin", "Explicit@Pass123") != nil {
		t.Fatalf("config username should apply when explicit username absent")
	}
}
