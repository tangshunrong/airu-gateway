package app

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestOpenAPIDocCoverage keeps docs/openapi.yaml in sync with the HTTP routes
// implemented by the gateway. It uses only stdlib text scanning (no YAML
// dependency) so it stays fast and works in every build environment.
func TestOpenAPIDocCoverage(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read docs/openapi.yaml: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "openapi: 3.1.") {
		t.Fatalf("docs/openapi.yaml must declare an OpenAPI 3.1.x version")
	}

	expected := map[string][]string{
		"/":                                 {"get"},
		"/healthz":                          {"get"},
		"/metrics":                          {"get"},
		"/debug/pprof/":                     {"get"},
		"/debug/pprof/cmdline":              {"get"},
		"/debug/pprof/profile":              {"get"},
		"/debug/pprof/{profile}":            {"get"},
		"/index.html":                       {"get"},
		"/dashboard":                        {"get"},
		"/logs":                             {"get"},
		"/reports":                          {"get"},
		"/assets/app.css":                   {"get"},
		"/assets/app.js":                    {"get"},
		"/favicon.ico":                      {"get"},
		"/v1/models":                        {"get"},
		"/v1/models/{id}":                   {"get"},
		"/v1/chat/completions":              {"post"},
		"/v1/messages":                      {"post"},
		"/v1/messages/count_tokens":         {"post"},
		"/v1/completions":                   {"post"},
		"/v1/embeddings":                    {"post"},
		"/v1/responses":                     {"post"},
		"/v1/{path}":                        {"post"},
		"/api/auth/invite":                  {"get"},
		"/api/auth/accept-invite":           {"post"},
		"/api/auth/login":                   {"post"},
		"/api/auth/logout":                  {"post"},
		"/api/auth/session":                 {"get"},
		"/api/auth/change-password":         {"post"},
		"/api/auth/oidc/login":              {"get"},
		"/api/auth/oidc/callback":           {"get"},
		"/api/auth/mfa/status":              {"get"},
		"/api/auth/mfa/setup":               {"post"},
		"/api/auth/mfa/enable":              {"post"},
		"/api/auth/mfa/disable":             {"post"},
		"/api/auth/sessions":                {"get"},
		"/api/auth/sessions/{id}":           {"delete", "post"},
		"/api/auth/sessions/{id}/revoke":    {"post"},
		"/api/auth/sessions/revoke-others":  {"post"},
		"/api/users":                        {"get", "post"},
		"/api/users/invites":                {"get", "post"},
		"/api/users/invites/{id}":           {"delete"},
		"/api/users/{username}":             {"put", "post", "delete"},
		"/api/users/{username}/mfa/reset":   {"post"},
		"/api/overview":                     {"get"},
		"/api/config":                       {"get", "put", "post"},
		"/api/tenant/config":                {"get", "put", "post"},
		"/api/datasources/test":             {"post"},
		"/api/upstreams/test":               {"post"},
		"/api/models/discover":              {"post"},
		"/api/cache":                        {"delete"},
		"/api/cache/invalidate":             {"post"},
		"/api/logs":                         {"get"},
		"/api/logs/stream":                  {"get"},
		"/api/reports/status":               {"get"},
		"/api/reports/recordings/start":     {"post"},
		"/api/reports/recordings/stop":      {"post"},
		"/api/reports/history":              {"post"},
		"/api/reports/history/export":       {"get"},
		"/api/reports/sessions/{id}":        {"get", "delete"},
		"/api/reports/sessions/{id}/export": {"get"},
		"/api/keys":                         {"get", "post"},
		"/api/keys/settings":                {"post"},
		"/api/keys/{id}":                    {"put", "delete", "post"},
		"/api/keys/{id}/revoke":             {"post"},
		"/api/keys/{id}/rotate":             {"post"},
		"/api/billing/export":               {"get"},
		"/api/billing/usage":                {"get"},
		"/api/billing/invoice":              {"get"},
		"/api/billing/invoices":             {"get"},
		"/api/billing/invoices/close":       {"post"},
		"/api/billing/reconcile":            {"get", "post"},
		"/api/billing/sync":                 {"post"},
		"/api/audit":                        {"get"},
		"/api/audit/verify":                 {"get"},
		"/internal/cluster/snapshot":        {"get"},
		"/internal/cluster/apply":           {"post"},
		"/internal/cluster/revoke":          {"post"},
	}

	pathRe := regexp.MustCompile(`^  (/\S*):\s*$`)
	methodRe := regexp.MustCompile(`^    (get|put|post|delete|options|head|patch|trace):\s*$`)

	got := map[string]map[string]bool{}
	inPaths := false
	currentPath := ""
	for i, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if !inPaths {
			if line == "paths:" {
				inPaths = true
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// A non-indented line starts the next top-level document section.
		if !strings.HasPrefix(line, " ") {
			break
		}
		if m := pathRe.FindStringSubmatch(line); m != nil {
			currentPath = m[1]
			if got[currentPath] == nil {
				got[currentPath] = map[string]bool{}
			}
			continue
		}
		if m := methodRe.FindStringSubmatch(line); m != nil {
			if currentPath == "" {
				t.Fatalf("line %d: method %q found outside a path item", i+1, m[1])
			}
			got[currentPath][m[1]] = true
		}
	}

	var missingPaths, missingMethods []string
	for path, methods := range expected {
		ops, ok := got[path]
		if !ok {
			missingPaths = append(missingPaths, path)
			continue
		}
		for _, method := range methods {
			if !ops[method] {
				missingMethods = append(missingMethods, strings.ToUpper(method)+" "+path)
			}
		}
	}
	sort.Strings(missingPaths)
	sort.Strings(missingMethods)
	if len(missingPaths) > 0 {
		t.Errorf("docs/openapi.yaml is missing paths:\n  %s", strings.Join(missingPaths, "\n  "))
	}
	if len(missingMethods) > 0 {
		t.Errorf("docs/openapi.yaml is missing operations:\n  %s", strings.Join(missingMethods, "\n  "))
	}
}
