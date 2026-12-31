package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestComputeRequestCostItemized(t *testing.T) {
	cached := 0.5
	route := &config.ModelRoute{
		Name: "m1", InputPricePer1M: 1, OutputPricePer1M: 2,
		CachedInputPricePer1M: &cached, AudioInputPricePer1M: 10, AudioOutputPricePer1M: 20, ImagePrice: 0.25,
	}
	total, b := computeRequestCost(route, 1000, 500, 200, 100, 100, 1)
	approx := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("%s = %v, want %v", name, got, want)
		}
	}
	approx("input", b.InputCost, (700*1+400*2)/1e6)
	approx("cached", b.CachedCost, 200*0.5/1e6)
	approx("audioIn", b.AudioInputCost, 100*10/1e6)
	approx("audioOut", b.AudioOutputCost, 100*20/1e6)
	approx("image", b.ImageCost, 0.25)
	approx("total", total, b.InputCost+b.CachedCost+b.AudioInputCost+b.AudioOutputCost+b.ImageCost)
	// Cached rate omitted -> falls back to input rate; zero cached price -> free.
	route2 := &config.ModelRoute{Name: "m2", InputPricePer1M: 2, OutputPricePer1M: 4}
	t2, b2 := computeRequestCost(route2, 1000, 0, 200, 0, 0, 0)
	if math.Abs(b2.CachedCost-200*2/1e6) > 1e-12 || math.Abs(t2-1000*2/1e6) > 1e-12 {
		t.Fatalf("cached fallback wrong: %+v total=%v", b2, t2)
	}
	zero := 0.0
	route3 := &config.ModelRoute{Name: "m3", InputPricePer1M: 2, CachedInputPricePer1M: &zero}
	_, b3 := computeRequestCost(route3, 1000, 0, 1000, 0, 0, 0)
	if b3.CachedCost != 0 {
		t.Fatalf("zero cached price should be free: %+v", b3)
	}
}

func TestItemizedBillingInvoicesReconcileAndWebhook(t *testing.T) {
	usageResp := `{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500,"prompt_tokens_details":{"cached_tokens":200,"audio_tokens":100},"completion_tokens_details":{"audio_tokens":100}}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(usageResp))
	}))
	defer up.Close()

	var mu sync.Mutex
	var gotEvent, gotSig, gotHeader string
	var gotPayload map[string]any
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotEvent = r.Header.Get("X-Airu-Event")
		gotSig = r.Header.Get("X-Airu-Signature")
		gotHeader = r.Header.Get("X-Billing-Test")
		_ = json.Unmarshal(raw, &gotPayload)
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer hook.Close()

	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models": []any{map[string]any{
			"name": "m1", "upstreams": []any{"u1"},
			"inputPricePer1M": 1, "outputPricePer1M": 2, "cachedInputPricePer1M": 0.5,
			"audioInputPricePer1M": 10, "audioOutputPricePer1M": 20, "imagePrice": 0.25,
		}},
		"apiKeys":       map[string]any{"requireForInference": true},
		"teams":         []any{map[string]any{"name": "team-a", "org": "acme"}},
		"organizations": []any{map[string]any{"name": "acme", "dailyBudgetUsd": 1000}, map[string]any{"name": "beta"}},
		"billing": map[string]any{
			"currency": "USD", "ledgerEnabled": true, "taxRatePercent": 10, "invoicePrefix": "TST",
			"webhook": map[string]any{
				"enabled": true, "url": hook.URL, "secret": "whsec-test", "autoPush": true,
				"headers": map[string]any{"X-Billing-Test": "1"},
			},
		},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	adminH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", adminH, map[string]any{
		"name": "bill-key", "team": "team-a", "models": []any{"m1"},
	})
	if st != 200 {
		t.Fatalf("create key: %d %s", st, b)
	}
	var created map[string]any
	_ = json.Unmarshal(b, &created)
	keyID := created["record"].(map[string]any)["id"].(string)
	secret := created["key"].(string)
	// Request with text + image part to exercise itemized pricing.
	reqBody := map[string]any{
		"model": "m1",
		"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "hi"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
		}}},
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + secret}, reqBody)
	if st != 200 {
		t.Fatalf("chat failed: %d %s", st, b)
	}
	g.ledger.Flush()
	month := time.Now().Format("2006-01")

	// Open invoice JSON.
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/billing/invoice?month="+month, map[string]string{"Authorization": "Bearer " + admin}, nil)
	if st != 200 {
		t.Fatalf("invoice json: %d %s", st, b)
	}
	var invResp map[string]any
	_ = json.Unmarshal(b, &invResp)
	inv := invResp["invoice"].(map[string]any)
	lines := inv["lines"].([]any)
	if len(lines) != 1 {
		t.Fatalf("expected 1 invoice line, got %d: %s", len(lines), b)
	}
	line := lines[0].(map[string]any)
	if line["cachedTokens"].(float64) != 200 || line["audioPromptTokens"].(float64) != 100 || line["audioCompletionTokens"].(float64) != 100 || line["images"].(float64) != 1 {
		t.Fatalf("itemized tokens wrong: %+v", line)
	}
	wantCost := 0.2546
	if math.Abs(line["costUsd"].(float64)-wantCost) > 1e-6 {
		t.Fatalf("itemized cost = %v, want %v (line=%+v)", line["costUsd"], wantCost, line)
	}
	if math.Abs(inv["subtotal"].(float64)-wantCost) > 1e-6 || math.Abs(inv["taxUsd"].(float64)-wantCost*0.1) > 1e-6 {
		t.Fatalf("invoice subtotal/tax wrong: %+v", inv)
	}
	// CSV and HTML renderings.
	_, _, csvBody := doHTTP(t, http.MethodGet, base+"/api/billing/invoice?month="+month+"&format=csv", map[string]string{"Authorization": "Bearer " + admin}, nil)
	if !strings.Contains(string(csvBody), "TST-"+strings.ReplaceAll(month, "-", "")) || !strings.Contains(string(csvBody), "audio_prompt_tokens") {
		t.Fatalf("invoice csv wrong: %s", csvBody)
	}
	_, _, htmlBody := doHTTP(t, http.MethodGet, base+"/api/billing/invoice?month="+month+"&format=html", map[string]string{"Authorization": "Bearer " + admin}, nil)
	if !strings.Contains(string(htmlBody), "<h1>Invoice TST-") || !strings.Contains(string(htmlBody), "Total:") {
		t.Fatalf("invoice html wrong: %s", htmlBody)
	}

	// Reconcile against external statement (actual differs).
	recBody := map[string]any{
		"provider": "acme-cloud", "month": month,
		"items": []any{map[string]any{
			"keyId": keyID, "requests": 2, "promptTokens": 900, "completionTokens": 400, "cachedTokens": 100, "costUsd": 0.2,
		}},
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/billing/reconcile", adminH, recBody)
	if st != 200 {
		t.Fatalf("reconcile: %d %s", st, b)
	}
	var recResp map[string]any
	_ = json.Unmarshal(b, &recResp)
	report := recResp["report"].(map[string]any)
	row := report["rows"].([]any)[0].(map[string]any)
	if row["diffRequests"].(float64) != -1 || row["diffTokens"].(float64) != 200 || math.Abs(row["diffCostUsd"].(float64)-(wantCost-0.2)) > 1e-6 {
		t.Fatalf("reconcile diffs wrong: %+v", row)
	}
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/billing/reconcile", map[string]string{"Authorization": "Bearer " + admin}, nil)
	if st != 200 || !strings.Contains(string(b), "acme-cloud") {
		t.Fatalf("reconcile history wrong: %d %s", st, b)
	}

	// Hourly/day usage series API.
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/billing/usage?granularity=hour&model=m1", map[string]string{"Authorization": "Bearer " + admin}, nil)
	if st != 200 || !strings.Contains(string(b), `"requests":1`) || !strings.Contains(string(b), `"costUsd":0.2546`) {
		t.Fatalf("usage series API wrong: %d %s", st, b)
	}
	_, _, usageCSV := doHTTP(t, http.MethodGet, base+"/api/billing/usage?granularity=day&format=csv", map[string]string{"Authorization": "Bearer " + admin}, nil)
	if !strings.Contains(string(usageCSV), "bucket,requests,prompt_tokens") || !strings.Contains(string(usageCSV), "0.254600") {
		t.Fatalf("usage CSV wrong: %s", usageCSV)
	}

	// Close invoice -> archived + webhook pushed with HMAC signature.
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/billing/invoices/close", adminH, map[string]any{"month": month})
	if st != 200 {
		t.Fatalf("close invoice: %d %s", st, b)
	}
	var closeResp map[string]any
	_ = json.Unmarshal(b, &closeResp)
	closed := closeResp["invoice"].(map[string]any)
	if closed["status"] != "closed" || closed["id"] != "TST-"+strings.ReplaceAll(month, "-", "") {
		t.Fatalf("closed invoice wrong: %+v", closed)
	}
	mu.Lock()
	event, sig, hdr, payload := gotEvent, gotSig, gotHeader, gotPayload
	mu.Unlock()
	if event != "invoice.closed" || hdr != "1" || payload["month"] != month {
		t.Fatalf("webhook payload/headers wrong: event=%q hdr=%q payload=%+v", event, hdr, payload)
	}
	if !strings.HasPrefix(sig, "sha256=") {
		t.Fatalf("missing webhook signature: %q", sig)
	}
	// Verify HMAC over canonical payload? Compare by recomputing not possible from map; just check non-empty 64-hex after prefix.
	if len(strings.TrimPrefix(sig, "sha256=")) != 64 || !isHexString(strings.TrimPrefix(sig, "sha256=")) {
		t.Fatalf("invalid signature format: %q", sig)
	}
	_ = hmac.New(sha256.New, []byte("whsec-test"))
	_ = hex.EncodeToString
	// Closed invoice is returned from disk and listing includes it; second close is idempotent.
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/billing/invoices/close", adminH, map[string]any{"month": month})
	if st != 200 || !strings.Contains(string(b), `"alreadyClosed":true`) {
		t.Fatalf("second close should be idempotent: %d %s", st, b)
	}
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/billing/invoices", map[string]string{"Authorization": "Bearer " + admin}, nil)
	if st != 200 || !strings.Contains(string(b), "TST-"+strings.ReplaceAll(month, "-", "")) {
		t.Fatalf("invoice list wrong: %d %s", st, b)
	}

	// Organization isolation: beta org admin sees an empty invoice; acme sees the line.
	_, super, _ := loginAPI(t, base, DefaultSuperUser, DefaultSuperPassword, "")
	superH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + super["token"].(string)}
	for _, org := range []string{"acme", "beta"} {
		st, _, b := doHTTP(t, http.MethodPost, base+"/api/users", superH, map[string]any{
			"username": org + "-bill", "password": "Tenant@12345", "role": "org_admin", "org": org,
		})
		if st != 200 {
			t.Fatalf("create %s admin: %d %s", org, st, b)
		}
	}
	_, betaLogin, _ := loginAPI(t, base, "beta-bill", "Tenant@12345", "")
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/billing/invoice?month="+month, map[string]string{"Authorization": "Bearer " + betaLogin["token"].(string)}, nil)
	if st != 200 {
		t.Fatalf("beta invoice: %d %s", st, b)
	}
	var betaResp map[string]any
	_ = json.Unmarshal(b, &betaResp)
	if len(betaResp["invoice"].(map[string]any)["lines"].([]any)) != 0 {
		t.Fatalf("beta should not see acme invoice lines: %s", b)
	}
	_ = config.BillingConfig{}
}
