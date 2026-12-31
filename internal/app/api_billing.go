package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
}

func renderInvoiceHTML(inv *Invoice) string {
	var b strings.Builder
	b.WriteString("<!doctype html><html><head><meta charset=\"utf-8\"><title>Invoice " + htmlEscape(inv.ID) + "</title>")
	b.WriteString("<style>body{font-family:system-ui,sans-serif;margin:32px;color:#1f2937}table{border-collapse:collapse;width:100%;margin-top:16px}th,td{border:1px solid #d1d5db;padding:6px 8px;font-size:12px;text-align:left}th{background:#f3f4f6}.num{text-align:right;font-variant-numeric:tabular-nums}.meta{color:#4b5563;font-size:13px}.totals{margin-top:16px;font-size:14px;text-align:right}</style></head><body>")
	b.WriteString("<h1>Invoice " + htmlEscape(inv.ID) + "</h1>")
	b.WriteString(fmt.Sprintf("<p class=\"meta\">Period: %s · Status: %s · Currency: %s · Generated: %s</p>", htmlEscape(inv.Month), htmlEscape(inv.Status), htmlEscape(inv.Currency), time.UnixMilli(inv.GeneratedAt).Format("2006-01-02 15:04:05")))
	if inv.Org != "" {
		b.WriteString("<p class=\"meta\">Organization: " + htmlEscape(inv.Org) + "</p>")
	}
	b.WriteString("<table><thead><tr><th>Org</th><th>Team</th><th>Key</th><th>Model</th><th class=\"num\">Requests</th><th class=\"num\">Prompt</th><th class=\"num\">Completion</th><th class=\"num\">Cached</th><th class=\"num\">Audio In/Out</th><th class=\"num\">Images</th><th class=\"num\">Input</th><th class=\"num\">Cached $</th><th class=\"num\">Audio $</th><th class=\"num\">Image $</th><th class=\"num\">Total</th></tr></thead><tbody>")
	for _, l := range inv.Lines {
		b.WriteString(fmt.Sprintf("<tr><td>%s</td><td>%s</td><td>%s (%s)</td><td>%s</td><td class=\"num\">%d</td><td class=\"num\">%d</td><td class=\"num\">%d</td><td class=\"num\">%d</td><td class=\"num\">%d/%d</td><td class=\"num\">%d</td><td class=\"num\">%.6f</td><td class=\"num\">%.6f</td><td class=\"num\">%.6f</td><td class=\"num\">%.6f</td><td class=\"num\">%.6f</td></tr>",
			htmlEscape(l.Org), htmlEscape(l.Team), htmlEscape(l.KeyName), htmlEscape(l.KeyID), htmlEscape(l.Model),
			l.Requests, l.PromptTokens, l.CompletionTokens, l.CachedTokens, l.AudioPromptTokens, l.AudioCompletionTokens, l.Images,
			l.InputCost, l.CachedCost, l.AudioInputCost+l.AudioOutputCost, l.ImageCost, l.CostUsd))
	}
	b.WriteString("</tbody></table>")
	b.WriteString(fmt.Sprintf("<div class=\"totals\">Subtotal: %.6f %s<br>Tax (%.2f%%): %.6f %s<br><strong>Total: %.6f %s</strong></div>", inv.Subtotal, htmlEscape(inv.Currency), inv.TaxRatePercent, inv.TaxUsd, htmlEscape(inv.Currency), inv.Total, htmlEscape(inv.Currency)))
	b.WriteString("</body></html>")
	return b.String()
}

func renderInvoiceCSV(inv *Invoice) string {
	var buf bytes.Buffer
	csvEscape := func(v string) string {
		if strings.ContainsAny(v, ",\"\r\n") {
			return `"` + strings.ReplaceAll(v, `"`, `""`) + `"`
		}
		return v
	}
	writeRow := func(cols []string) {
		for i, c := range cols {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.WriteString(csvEscape(c))
		}
		buf.WriteString("\r\n")
	}
	writeRow([]string{
		"invoice_id", "month", "org", "team", "key_id", "key_name", "model", "requests",
		"prompt_tokens", "completion_tokens", "cached_tokens", "audio_prompt_tokens", "audio_completion_tokens", "images",
		"input_cost", "cached_cost", "audio_input_cost", "audio_output_cost", "image_cost", "cost_usd", "estimated_requests",
	})
	for _, l := range inv.Lines {
		writeRow([]string{
			inv.ID, inv.Month, l.Org, l.Team, l.KeyID, l.KeyName, l.Model,
			strconv.FormatInt(l.Requests, 10), strconv.FormatInt(l.PromptTokens, 10), strconv.FormatInt(l.CompletionTokens, 10),
			strconv.FormatInt(l.CachedTokens, 10), strconv.FormatInt(l.AudioPromptTokens, 10), strconv.FormatInt(l.AudioCompletionTokens, 10),
			strconv.FormatInt(l.Images, 10), strconv.FormatFloat(l.InputCost, 'f', 6, 64), strconv.FormatFloat(l.CachedCost, 'f', 6, 64),
			strconv.FormatFloat(l.AudioInputCost, 'f', 6, 64), strconv.FormatFloat(l.AudioOutputCost, 'f', 6, 64),
			strconv.FormatFloat(l.ImageCost, 'f', 6, 64), strconv.FormatFloat(l.CostUsd, 'f', 6, 64), strconv.FormatInt(l.EstimatedRequests, 10),
		})
	}
	return buf.String()
}

func mapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func mapNum(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := metricNum(m[k]); ok {
			return v
		}
	}
	return 0
}

func (g *Gateway) billingReconcilePath() string {
	if g == nil || strings.TrimSpace(g.DataDir) == "" {
		return ""
	}
	return filepath.Join(g.DataDir, "billing-reconciliations.json")
}

func (g *Gateway) loadReconciliations() []map[string]any {
	path := g.billingReconcilePath()
	if path == "" {
		return []map[string]any{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	var list []map[string]any
	if json.Unmarshal(data, &list) != nil {
		return []map[string]any{}
	}
	return list
}

func (g *Gateway) saveReconciliation(report map[string]any) {
	path := g.billingReconcilePath()
	if path == "" {
		return
	}
	list := append(g.loadReconciliations(), report)
	if len(list) > 50 {
		list = list[len(list)-50:]
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o750)
	tmp := path + ".tmp-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if os.WriteFile(tmp, append(data, '\n'), 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// handleBillingAPI serves invoices, reconciliation and external billing sync endpoints.
func (g *Gateway) handleBillingAPI(w http.ResponseWriter, r *http.Request, pathname, method string, identity AuthIdentity) bool {
	if !strings.HasPrefix(pathname, "/api/billing/") {
		return false
	}
	if pathname == "/api/billing/export" {
		return false // handled by the legacy export route
	}
	switch pathname {
	case "/api/billing/invoice", "/api/billing/invoices", "/api/billing/invoices/close", "/api/billing/reconcile", "/api/billing/sync", "/api/billing/usage":
	default:
		return false
	}
	if !identityHasPerm(identity, PermBilling) {
		sendAPIError(w, http.StatusForbidden, "需要计费权限（billing:read）")
		return true
	}
	org := strings.TrimSpace(identity.Org)
	cfg := g.Config()
	now := time.Now().UnixMilli()
	switch {
	case pathname == "/api/billing/invoices" && method == http.MethodGet:
		months := g.ledger.Months()
		if g.ledger != nil {
			months = filterLedgerMonths(g.ledger, org)
		}
		out := map[string]any{"ok": true, "closed": g.listClosedInvoices(org), "months": months}
		if cfg != nil {
			out["currency"] = cfg.Billing.Currency
		}
		sendJSON(w, 200, out)
		return true
	case pathname == "/api/billing/invoice" && method == http.MethodGet:
		month := strings.TrimSpace(r.URL.Query().Get("month"))
		if month == "" {
			month = time.Now().Format("2006-01")
		}
		if !validBillingMonth(month) {
			sendAPIError(w, 400, "month 格式应为 YYYY-MM")
			return true
		}
		inv := g.loadClosedInvoice(month, org)
		if inv == nil {
			inv = g.buildCurrentInvoice(month, org, cfg)
		}
		format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
		switch format {
		case "csv":
			sendTextAttachment(w, "text/csv; charset=utf-8", fmt.Sprintf("%s.csv", inv.ID), renderInvoiceCSV(inv), true)
		case "html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(200)
			_, _ = w.Write([]byte(renderInvoiceHTML(inv)))
		default:
			sendJSON(w, 200, map[string]any{"ok": true, "invoice": inv})
		}
		return true
	case pathname == "/api/billing/invoices/close" && method == http.MethodPost:
		body, _ := readOptionalJSONBody(r, 32*1024)
		month := time.Now().Format("2006-01")
		push := cfg != nil && cfg.Billing.Webhook.Enabled && cfg.Billing.Webhook.AutoPush
		if body != nil {
			if mv := mapStr(body, "month"); mv != "" {
				month = mv
			}
			if pv, ok := body["push"].(bool); ok {
				push = pv
			}
		}
		if !validBillingMonth(month) {
			sendAPIError(w, 400, "month 格式应为 YYYY-MM")
			return true
		}
		if existing := g.loadClosedInvoice(month, org); existing != nil {
			sendJSON(w, 200, map[string]any{"ok": true, "invoice": existing, "alreadyClosed": true, "message": "该月发票已结算"})
			return true
		}
		inv := g.buildCurrentInvoice(month, org, cfg)
		inv.Status = "closed"
		inv.ClosedAt = now
		if push && cfg != nil && cfg.Billing.Webhook.Enabled {
			inv.Push = pushBillingWebhook(r.Context(), cfg.Billing, "invoice.closed", inv)
		}
		if err := g.saveInvoice(inv); err != nil {
			sendAPIError(w, 500, "保存发票失败："+err.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "invoice_close", inv.ID, fmt.Sprintf("month=%s total=%.6f lines=%d", month, inv.Total, len(inv.Lines)), true)
		sendJSON(w, 200, map[string]any{"ok": true, "invoice": inv, "message": "发票已结算并归档"})
		return true
	case pathname == "/api/billing/sync" && method == http.MethodPost:
		if cfg == nil || !cfg.Billing.Webhook.Enabled || strings.TrimSpace(cfg.Billing.Webhook.URL) == "" {
			sendAPIError(w, 400, "外部计费 Webhook 未启用（billing.webhook.enabled=true 并配置 url）")
			return true
		}
		body, _ := readOptionalJSONBody(r, 32*1024)
		month := time.Now().Format("2006-01")
		if body != nil {
			if mv := mapStr(body, "month"); mv != "" {
				month = mv
			}
		}
		if !validBillingMonth(month) {
			sendAPIError(w, 400, "month 格式应为 YYYY-MM")
			return true
		}
		inv := g.loadClosedInvoice(month, org)
		if inv == nil {
			inv = g.buildCurrentInvoice(month, org, cfg)
		}
		res := pushBillingWebhook(r.Context(), cfg.Billing, "invoice.sync", inv)
		if inv.Status == "closed" {
			inv.Push = res
			_ = g.saveInvoice(inv)
		}
		ok, _ := res["ok"].(bool)
		auditEvent(g, r, identity.Username, identity.Role, "billing_sync", inv.ID, fmt.Sprintf("ok=%v error=%v", ok, res["error"]), ok)
		sendJSON(w, 200, map[string]any{"ok": true, "pushed": ok, "result": res, "invoiceId": inv.ID})
		return true
	case pathname == "/api/billing/usage" && method == http.MethodGet:
		q := r.URL.Query()
		gran := strings.ToLower(strings.TrimSpace(q.Get("granularity")))
		if gran != "day" && gran != "month" {
			gran = "hour"
		}
		nowMs := time.Now().UnixMilli()
		fromMs, _ := parseUsageTime(q.Get("from"))
		toMs, _ := parseUsageTime(q.Get("to"))
		if fromMs == 0 && toMs == 0 {
			switch gran {
			case "hour":
				fromMs = nowMs - 24*int64(time.Hour/time.Millisecond)
				toMs = nowMs
			case "day":
				fromMs = nowMs - 30*24*int64(time.Hour/time.Millisecond)
				toMs = nowMs
			}
		}
		if toMs == 0 {
			toMs = nowMs
		}
		filterOrg := org
		if filterOrg == "" {
			filterOrg = strings.TrimSpace(q.Get("org"))
		}
		buckets := []UsageBucket{}
		if g.ledger != nil {
			buckets = g.ledger.UsageSeries(fromMs, toMs, gran, filterOrg, strings.TrimSpace(q.Get("team")), strings.TrimSpace(q.Get("model")), strings.TrimSpace(q.Get("keyId")))
		}
		if strings.ToLower(q.Get("format")) == "csv" {
			var buf bytes.Buffer
			writeRow := func(cols []string) {
				for i, c := range cols {
					if i > 0 {
						buf.WriteByte(',')
					}
					if strings.ContainsAny(c, ",\"\r\n") {
						buf.WriteString(`"` + strings.ReplaceAll(c, `"`, `""`) + `"`)
					} else {
						buf.WriteString(c)
					}
				}
				buf.WriteString("\r\n")
			}
			writeRow([]string{"bucket", "requests", "prompt_tokens", "completion_tokens", "cached_tokens", "audio_prompt_tokens", "audio_completion_tokens", "images", "input_cost", "cached_cost", "audio_input_cost", "audio_output_cost", "image_cost", "cost_usd", "estimated_requests"})
			for _, b := range buckets {
				writeRow([]string{
					b.Bucket, strconv.FormatInt(b.Requests, 10), strconv.FormatInt(b.PromptTokens, 10), strconv.FormatInt(b.CompletionTokens, 10),
					strconv.FormatInt(b.CachedTokens, 10), strconv.FormatInt(b.AudioPromptTokens, 10), strconv.FormatInt(b.AudioCompletionTokens, 10),
					strconv.FormatInt(b.Images, 10), strconv.FormatFloat(b.InputCost, 'f', 6, 64), strconv.FormatFloat(b.CachedCost, 'f', 6, 64),
					strconv.FormatFloat(b.AudioInputCost, 'f', 6, 64), strconv.FormatFloat(b.AudioOutputCost, 'f', 6, 64),
					strconv.FormatFloat(b.ImageCost, 'f', 6, 64), strconv.FormatFloat(b.CostUsd, 'f', 6, 64), strconv.FormatInt(b.EstimatedRequests, 10),
				})
			}
			sendTextAttachment(w, "text/csv; charset=utf-8", fmt.Sprintf("airu-usage-%s-%s.csv", gran, time.Now().Format("20060102-150405")), buf.String(), true)
			return true
		}
		sendJSON(w, 200, map[string]any{"ok": true, "granularity": gran, "from": fromMs, "to": toMs, "org": filterOrg, "buckets": buckets})
		return true
	case pathname == "/api/billing/reconcile" && method == http.MethodGet:
		sendJSON(w, 200, map[string]any{"ok": true, "reports": g.loadReconciliations()})
		return true
	case pathname == "/api/billing/reconcile" && method == http.MethodPost:
		body, err := readJSONBody(r, 2*1024*1024)
		if err != nil {
			he, _ := err.(*apiHTTPError)
			status := 400
			if he != nil {
				status = he.status
			}
			sendAPIError(w, status, "请求体无效")
			return true
		}
		m, _ := body.(map[string]any)
		if m == nil {
			sendAPIError(w, 400, "请求体必须是 JSON 对象")
			return true
		}
		month := mapStr(m, "month")
		if month == "" {
			month = time.Now().Format("2006-01")
		}
		if !validBillingMonth(month) {
			sendAPIError(w, 400, "month 格式应为 YYYY-MM")
			return true
		}
		provider := mapStr(m, "provider")
		if provider == "" {
			provider = "external"
		}
		items, _ := m["items"].([]any)
		if len(items) == 0 {
			sendAPIError(w, 400, "items 不能为空（每项至少包含 keyId/keyName 与实际用量）")
			return true
		}
		entries := []*ledgerEntry{}
		if g.ledger != nil {
			entries = g.ledger.MonthEntries(month, org, "")
		}
		type row struct {
			KeyID              string  `json:"keyId"`
			KeyName            string  `json:"keyName,omitempty"`
			Model              string  `json:"model,omitempty"`
			LocalRequests      int64   `json:"localRequests"`
			ActualRequests     int64   `json:"actualRequests"`
			DiffRequests       int64   `json:"diffRequests"`
			LocalTokens        int64   `json:"localTokens"`
			ActualTokens       int64   `json:"actualTokens"`
			DiffTokens         int64   `json:"diffTokens"`
			LocalCachedTokens  int64   `json:"localCachedTokens"`
			ActualCachedTokens int64   `json:"actualCachedTokens"`
			DiffCachedTokens   int64   `json:"diffCachedTokens"`
			LocalCostUsd       float64 `json:"localCostUsd"`
			ActualCostUsd      float64 `json:"actualCostUsd"`
			DiffCostUsd        float64 `json:"diffCostUsd"`
		}
		rows := make([]row, 0, len(items))
		var totalLocalReq, totalActualReq, totalLocalTok, totalActualTok int64
		var totalLocalCost, totalActualCost float64
		for i, rawItem := range items {
			im, ok := rawItem.(map[string]any)
			if !ok {
				sendAPIError(w, 400, fmt.Sprintf("items[%d] 必须是对象", i))
				return true
			}
			keyID := mapStr(im, "keyId", "key_id")
			keyName := mapStr(im, "keyName", "key_name")
			model := mapStr(im, "model")
			if keyID == "" && keyName == "" {
				sendAPIError(w, 400, fmt.Sprintf("items[%d] 必须包含 keyId 或 keyName", i))
				return true
			}
			actReq := int64(mapNum(im, "requests", "requestCount"))
			actPrompt := int64(mapNum(im, "promptTokens", "prompt_tokens", "inputTokens", "input_tokens"))
			actCompletion := int64(mapNum(im, "completionTokens", "completion_tokens", "outputTokens", "output_tokens"))
			actCached := int64(mapNum(im, "cachedTokens", "cached_tokens"))
			actCost := mapNum(im, "costUsd", "cost_usd", "cost")
			var locReq, locPrompt, locCompletion, locCached int64
			var locCost float64
			for _, e := range entries {
				if keyID != "" && e.KeyID != keyID {
					continue
				}
				if keyID == "" && e.KeyName != keyName {
					continue
				}
				if model != "" && e.Model != model {
					continue
				}
				locReq += e.Requests
				locPrompt += e.PromptTokens
				locCompletion += e.CompletionTokens
				locCached += e.CachedTokens
				locCost += e.CostUsd
			}
			r := row{
				KeyID: keyID, KeyName: keyName, Model: model,
				LocalRequests: locReq, ActualRequests: actReq, DiffRequests: locReq - actReq,
				LocalTokens: locPrompt + locCompletion, ActualTokens: actPrompt + actCompletion, DiffTokens: (locPrompt + locCompletion) - (actPrompt + actCompletion),
				LocalCachedTokens: locCached, ActualCachedTokens: actCached, DiffCachedTokens: locCached - actCached,
				LocalCostUsd: round6(locCost), ActualCostUsd: round6(actCost), DiffCostUsd: round6(locCost - actCost),
			}
			rows = append(rows, r)
			totalLocalReq += locReq
			totalActualReq += actReq
			totalLocalTok += locPrompt + locCompletion
			totalActualTok += actPrompt + actCompletion
			totalLocalCost += locCost
			totalActualCost += actCost
		}
		report := map[string]any{
			"id": fmt.Sprintf("rec-%d", now), "provider": provider, "month": month, "org": org,
			"generatedAt": now, "rows": rows,
			"totals": map[string]any{
				"localRequests": totalLocalReq, "actualRequests": totalActualReq, "diffRequests": totalLocalReq - totalActualReq,
				"localTokens": totalLocalTok, "actualTokens": totalActualTok, "diffTokens": totalLocalTok - totalActualTok,
				"localCostUsd": round6(totalLocalCost), "actualCostUsd": round6(totalActualCost), "diffCostUsd": round6(totalLocalCost - totalActualCost),
			},
		}
		g.saveReconciliation(report)
		auditEvent(g, r, identity.Username, identity.Role, "billing_reconcile", provider, fmt.Sprintf("month=%s rows=%d", month, len(rows)), true)
		sendJSON(w, 200, map[string]any{"ok": true, "report": report})
		return true
	}
	sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
	return true
}

func filterLedgerMonths(l *UsageLedger, org string) []string {
	if org == "" {
		return l.Months()
	}
	seen := map[string]bool{}
	for _, m := range l.Months() {
		if len(l.MonthEntries(m, org, "")) > 0 {
			seen[m] = true
		}
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	// sort descending months
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] > out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func parseUsageTime(v string) (int64, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		return n, true
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02T15", "2006-01-02", "2006-01"} {
		if tm, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return tm.UnixMilli(), true
		}
	}
	return 0, false
}
