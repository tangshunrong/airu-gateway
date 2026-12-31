package app

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestUserInviteLifecycleAndPersistence(t *testing.T) {
	raw := map[string]any{
		"logging":       map[string]any{"stdout": false, "flushIntervalMs": 50},
		"organizations": []any{map[string]any{"name": "acme"}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	st, super, _ := loginAPI(t, base, DefaultSuperUser, DefaultSuperPassword, "")
	if st != 200 {
		t.Fatalf("super login: %d", st)
	}
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + super["token"].(string)}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/users/invites", authH, map[string]any{
		"role": "org_admin", "org": "acme", "permissions": []any{"cache:manage"}, "ttlHours": 24,
	})
	if st != 200 {
		t.Fatalf("create invite: %d %s", st, b)
	}
	var created map[string]any
	_ = json.Unmarshal(b, &created)
	token, _ := created["token"].(string)
	inv, _ := created["invite"].(map[string]any)
	if token == "" || inv["role"] != "org_admin" || inv["org"] != "acme" {
		t.Fatalf("unexpected invite response: %s", b)
	}
	invID, _ := inv["id"].(string)
	// list includes invite
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/users/invites", authH, nil)
	if st != 200 || !strings.Contains(string(b), invID) {
		t.Fatalf("list invites: %d %s", st, b)
	}
	// public info
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/auth/invite?token="+token, nil, nil)
	if st != 200 || !strings.Contains(string(b), "org_admin") {
		t.Fatalf("get invite info: %d %s", st, b)
	}
	// accept creates account
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/auth/accept-invite", map[string]string{"Content-Type": "application/json"}, map[string]any{
		"token": token, "username": "invited", "password": "Invited@12345",
	})
	if st != 200 {
		t.Fatalf("accept invite: %d %s", st, b)
	}
	// token is one-time
	st, _, _ = doHTTP(t, http.MethodPost, base+"/api/auth/accept-invite", map[string]string{"Content-Type": "application/json"}, map[string]any{
		"token": token, "username": "invited2", "password": "Invited@12345",
	})
	if st == 200 {
		t.Fatalf("invite token must be single-use")
	}
	// login as invited user
	st, login, _ := loginAPI(t, base, "invited", "Invited@12345", "")
	if st != 200 || login["role"] != "org_admin" || login["org"] != "acme" {
		t.Fatalf("invited login failed: %d %+v", st, login)
	}
	// revoke a new invite
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/users/invites", authH, map[string]any{"role": "viewer"})
	if st != 200 {
		t.Fatalf("create second invite: %d %s", st, b)
	}
	var created2 map[string]any
	_ = json.Unmarshal(b, &created2)
	id2, _ := created2["invite"].(map[string]any)["id"].(string)
	st, _, b = doHTTP(t, http.MethodDelete, base+"/api/users/invites/"+id2, authH, nil)
	if st != 200 {
		t.Fatalf("revoke invite: %d %s", st, b)
	}
	// persisted state must not leak invite token in plain text
	dir := t.TempDir()
	am := NewAuthManager(Options{DataDir: dir})
	view, rawToken, err := am.CreateInvite(InviteInput{Role: "viewer"}, "tester")
	if err != nil || view.ID == "" {
		t.Fatalf("direct create invite: %v", err)
	}
	stateBytes, rerr := os.ReadFile(am.statePath)
	if rerr != nil {
		t.Fatalf("read auth-state: %v", rerr)
	}
	if strings.Contains(string(stateBytes), rawToken) {
		t.Fatalf("auth-state must not contain plaintext invite token")
	}
	am2 := NewAuthManager(Options{DataDir: dir})
	if got := am2.ListInvites(); len(got) != 1 || got[0].ID != view.ID {
		t.Fatalf("invite not reloaded from auth-state: %+v", got)
	}
	if _, gerr := am2.GetInvite(rawToken); gerr != nil {
		t.Fatalf("invite token should still resolve after reload: %v", gerr)
	}
}
