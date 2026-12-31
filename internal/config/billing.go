package config

import (
	"net/url"
	"strings"
)

// BillingWebhookConfig configures pushing closed invoices / usage summaries to an external billing system.
type BillingWebhookConfig struct {
	Enabled   bool              `json:"enabled"`
	URL       string            `json:"url"`
	Secret    string            `json:"secret,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	TimeoutMs float64           `json:"timeoutMs"`
	AutoPush  bool              `json:"autoPush"`
}

// BillingConfig configures the usage ledger, monthly invoices, reconciliation and external billing webhook.
type BillingConfig struct {
	Currency        string               `json:"currency"`
	LedgerEnabled   bool                 `json:"ledgerEnabled"`
	LedgerMaxMonths float64              `json:"ledgerMaxMonths"`
	TaxRatePercent  float64              `json:"taxRatePercent"`
	InvoicePrefix   string               `json:"invoicePrefix"`
	Webhook         BillingWebhookConfig `json:"webhook"`
}

func DefaultBilling() BillingConfig {
	return BillingConfig{
		Currency: "USD", LedgerEnabled: true, LedgerMaxMonths: 24, TaxRatePercent: 0, InvoicePrefix: "INV",
		Webhook: BillingWebhookConfig{Enabled: false, URL: "", TimeoutMs: 3000, Headers: map[string]string{}, AutoPush: true},
	}
}

func normalizeBilling(raw any) BillingConfig {
	d := DefaultBilling()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	w := mergeRaw(src, "webhook")
	out := BillingConfig{
		Currency:      strings.ToUpper(strings.TrimSpace(toStr(src["currency"]))),
		LedgerEnabled: d.LedgerEnabled, LedgerMaxMonths: numOr(src["ledgerMaxMonths"], d.LedgerMaxMonths),
		TaxRatePercent: numOr(src["taxRatePercent"], d.TaxRatePercent),
		InvoicePrefix:  strings.TrimSpace(toStr(src["invoicePrefix"])),
		Webhook: BillingWebhookConfig{
			Enabled: d.Webhook.Enabled, URL: strings.TrimSpace(toStr(w["url"])), Secret: toStr(w["secret"]),
			TimeoutMs: numOr(w["timeoutMs"], d.Webhook.TimeoutMs), AutoPush: d.Webhook.AutoPush, Headers: map[string]string{},
		},
	}
	if v, ok := src["ledgerEnabled"].(bool); ok {
		out.LedgerEnabled = v
	}
	if v, ok := w["enabled"].(bool); ok {
		out.Webhook.Enabled = v
	}
	if v, ok := w["autoPush"].(bool); ok {
		out.Webhook.AutoPush = v
	}
	if rawHeaders, ok := isMap(w["headers"]); ok {
		for k, v := range rawHeaders {
			name := strings.TrimSpace(k)
			if name != "" && len(out.Webhook.Headers) < 64 {
				out.Webhook.Headers[name] = toStr(v)
			}
		}
	}
	if out.Currency == "" {
		out.Currency = "USD"
	}
	if out.LedgerMaxMonths < 1 {
		out.LedgerMaxMonths = d.LedgerMaxMonths
	}
	if out.LedgerMaxMonths > 120 {
		out.LedgerMaxMonths = 120
	}
	if out.InvoicePrefix == "" {
		out.InvoicePrefix = d.InvoicePrefix
	}
	if out.Webhook.TimeoutMs < 100 {
		out.Webhook.TimeoutMs = d.Webhook.TimeoutMs
	}
	if out.Webhook.TimeoutMs > 30000 {
		out.Webhook.TimeoutMs = 30000
	}
	return out
}

func validateBillingConfig(cfg *Config) []string {
	b := cfg.Billing
	if b.TaxRatePercent < 0 || b.TaxRatePercent > 100 {
		return []string{"billing.taxRatePercent 应在 0-100 之间"}
	}
	var errs []string
	if len(b.Currency) > 8 || hasControl(b.Currency) {
		errs = append(errs, "billing.currency 无效")
	}
	if len([]rune(b.InvoicePrefix)) > 32 || hasControl(b.InvoicePrefix) {
		errs = append(errs, "billing.invoicePrefix 无效（最长 32 字符）")
	}
	if b.Webhook.Enabled {
		if b.Webhook.URL == "" {
			errs = append(errs, "billing.webhook.enabled=true 时必须配置 url")
		} else if u, err := url.Parse(b.Webhook.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, "billing.webhook.url 必须是有效的 http(s) URL")
		}
	}
	return errs
}
