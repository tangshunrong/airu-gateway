package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type billingTotals struct {
	Requests         int64   `json:"requests"`
	Tokens           int64   `json:"tokens"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CostUsd          float64 `json:"costUsd"`
	DailyCostUsd     float64 `json:"dailyCostUsd"`
	MonthlyCostUsd   float64 `json:"monthlyCostUsd"`
	Errors           int64   `json:"errors"`
}

// handleBillingExport exports API key usage/cost as CSV or JSON (admin/superuser).
func (g *Gateway) handleBillingExport(w http.ResponseWriter, r *http.Request, identity AuthIdentity) {
	now := time.Now().UnixMilli()
	allKeys := []APIKeyRecord{}
	if g.APIKeys != nil {
		allKeys = g.APIKeys.List()
	}
	orgFilter := strings.TrimSpace(identity.Org)
	keys := make([]APIKeyRecord, 0, len(allKeys))
	for _, k := range allKeys {
		if orgFilter == "" || k.Org == orgFilter {
			keys = append(keys, k)
		}
	}
	cfg := g.Config()
	totals := billingTotals{}
	type teamRow struct {
		Name             string  `json:"name"`
		DailyCostUsd     float64 `json:"dailyCostUsd"`
		MonthlyCostUsd   float64 `json:"monthlyCostUsd"`
		DailyBudgetUsd   float64 `json:"dailyBudgetUsd"`
		MonthlyBudgetUsd float64 `json:"monthlyBudgetUsd"`
		Keys             int     `json:"keys"`
	}
	teams := []teamRow{}
	teamIndex := map[string]int{}
	if cfg != nil {
		for _, tm := range cfg.Teams {
			teamIndex[tm.Name] = len(teams)
			teams = append(teams, teamRow{Name: tm.Name, DailyBudgetUsd: tm.DailyBudgetUsd, MonthlyBudgetUsd: tm.MonthlyBudgetUsd})
		}
	}
	for _, k := range keys {
		totals.Requests += k.Requests
		totals.Tokens += k.Tokens
		totals.PromptTokens += k.PromptTokens
		totals.CompletionTokens += k.CompletionTokens
		totals.CostUsd += k.CostUsd
		totals.DailyCostUsd += k.DailyCostUsd
		totals.MonthlyCostUsd += k.MonthlyCostUsd
		totals.Errors += k.Errors
		if k.Team != "" {
			idx, ok := teamIndex[k.Team]
			if !ok {
				idx = len(teams)
				teamIndex[k.Team] = idx
				teams = append(teams, teamRow{Name: k.Team})
			}
			teams[idx].DailyCostUsd += k.DailyCostUsd
			teams[idx].MonthlyCostUsd += k.MonthlyCostUsd
			teams[idx].Keys++
		}
	}
	teamIdx := map[string]int{}
	if cfg != nil {
		for i, tm := range cfg.Teams {
			teamIdx[tm.Name] = i
		}
	}
	for i := range teams {
		if idx, ok := teamIdx[teams[i].Name]; ok {
			teams[i].DailyBudgetUsd = cfg.Teams[idx].DailyBudgetUsd
			teams[i].MonthlyBudgetUsd = cfg.Teams[idx].MonthlyBudgetUsd
		}
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "csv" {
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
			"key_id", "key_name", "team", "active", "requests", "tokens", "prompt_tokens", "completion_tokens",
			"cost_usd", "daily_cost_usd", "monthly_cost_usd", "errors", "budget_usd", "daily_budget_usd",
			"monthly_budget_usd", "models", "last_used_at_ms",
		})
		ptrVal := func(p *float64) string {
			if p == nil {
				return ""
			}
			return strconv.FormatFloat(*p, 'f', -1, 64)
		}
		for _, k := range keys {
			var rl *APIKeyRateLimit
			if k.RateLimit != nil {
				rl = k.RateLimit
			}
			budget, dailyBudget, monthlyBudget := "", "", ""
			if rl != nil {
				budget, dailyBudget, monthlyBudget = ptrVal(rl.BudgetUsd), ptrVal(rl.DailyBudgetUsd), ptrVal(rl.MonthlyBudgetUsd)
			}
			writeRow([]string{
				k.ID, k.Name, k.Team, strconv.FormatBool(k.Active),
				strconv.FormatInt(k.Requests, 10), strconv.FormatInt(k.Tokens, 10),
				strconv.FormatInt(k.PromptTokens, 10), strconv.FormatInt(k.CompletionTokens, 10),
				strconv.FormatFloat(k.CostUsd, 'f', 6, 64), strconv.FormatFloat(k.DailyCostUsd, 'f', 6, 64),
				strconv.FormatFloat(k.MonthlyCostUsd, 'f', 6, 64), strconv.FormatInt(k.Errors, 10),
				budget, dailyBudget, monthlyBudget, strings.Join(k.Models, "|"), strconv.FormatInt(k.LastUsedAt, 10),
			})
		}
		sendTextAttachment(w, "text/csv; charset=utf-8", fmt.Sprintf("airu-billing-%s.csv", time.UnixMilli(now).Format("20060102-150405")), buf.String(), true)
		return
	}
	payload := map[string]any{
		"generatedAt": now, "totals": totals, "teams": teams, "keys": keys,
	}
	b, _ := json.MarshalIndent(payload, "", "  ")
	sendTextAttachment(w, "application/json; charset=utf-8", fmt.Sprintf("airu-billing-%s.json", time.UnixMilli(now).Format("20060102-150405")), string(b)+"\n", false)
}
