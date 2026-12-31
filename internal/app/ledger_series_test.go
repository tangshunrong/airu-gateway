package app

import (
	"testing"
	"time"
)

func TestUsageLedgerHourlyDailySeriesAndPersistence(t *testing.T) {
	dir := t.TempDir()
	l := NewUsageLedger(dir)
	now := time.Now()
	t1 := now.Add(-26 * time.Hour)
	t2 := now.Add(-26*time.Hour + 20*time.Minute)
	t3 := now.Add(-3 * time.Hour)
	add := func(ts time.Time, keyID, keyName, team, org, model string, prompt, completion int, cost float64, est bool) {
		l.Add(UsageLedgerRecord{
			Time: ts.UnixMilli(), KeyID: keyID, KeyName: keyName, Team: team, Org: org, Model: model, Requests: 1,
			PromptTokens: prompt, CompletionTokens: completion, CostUsd: cost,
			Breakdown: costBreakdown{InputCost: cost, TotalCost: cost}, Estimated: est,
		})
	}
	add(t1, "k1", "key-one", "team-a", "acme", "m1", 100, 50, 0.10, false)
	add(t2, "k1", "key-one", "team-a", "acme", "m1", 200, 100, 0.20, true)
	add(t2, "k2", "key-two", "team-b", "beta", "m2", 30, 10, 0.02, false)
	add(t3, "k1", "key-one", "team-a", "acme", "m1", 50, 25, 0.05, false)
	if err := l.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	// Reload from disk and verify hourly detail survives.
	l2 := NewUsageLedger(dir)
	hours := l2.UsageSeries(0, time.Now().Add(time.Hour).UnixMilli(), "hour", "acme", "", "", "")
	if len(hours) < 2 {
		t.Fatalf("expected multiple hourly buckets, got %+v", hours)
	}
	totalReq, totalCost := int64(0), 0.0
	for _, b := range hours {
		totalReq += b.Requests
		totalCost += b.CostUsd
	}
	if totalReq != 3 || round6(totalCost) != 0.35 {
		t.Fatalf("acme hourly totals wrong: req=%d cost=%v buckets=%+v", totalReq, totalCost, hours)
	}
	// Filters: team-a + model m1 + estimated count preserved.
	filtered := l2.UsageSeries(0, time.Now().Add(time.Hour).UnixMilli(), "hour", "acme", "team-a", "m1", "k1")
	if len(filtered) < 2 {
		t.Fatalf("filtered series missing buckets: %+v", filtered)
	}
	est := int64(0)
	for _, b := range filtered {
		est += b.EstimatedRequests
	}
	if est != 1 {
		t.Fatalf("estimated requests should be preserved, got %d", est)
	}
	// Day aggregation.
	days := l2.UsageSeries(0, time.Now().Add(time.Hour).UnixMilli(), "day", "", "", "", "")
	dayMap := map[string]UsageBucket{}
	for _, b := range days {
		dayMap[b.Bucket] = b
	}
	if dayMap[t1.In(time.Local).Format("2006-01-02")].Requests < 2 {
		t.Fatalf("day bucket missing combined t1/t2 requests: %+v", dayMap)
	}
	if dayMap[t3.In(time.Local).Format("2006-01-02")].Requests < 1 {
		t.Fatalf("day bucket missing t3 request: %+v", dayMap)
	}
	// Hour granularity range filter excludes old t1/t2 when from is recent.
	recent := l2.UsageSeries(t3.Add(-time.Minute).UnixMilli(), time.Now().Add(time.Hour).UnixMilli(), "hour", "acme", "", "", "")
	if len(recent) != 1 || recent[0].Requests != 1 {
		t.Fatalf("recent range filter wrong: %+v", recent)
	}
	// Month aggregation includes all records.
	months := l2.UsageSeries(0, time.Now().Add(time.Hour).UnixMilli(), "month", "acme", "", "", "")
	if len(months) == 0 || months[0].Requests != 3 {
		t.Fatalf("month aggregation wrong: %+v", months)
	}
	// MaxMonths pruning config takes effect on save.
	l2.SetMaxMonths(1)
	l2.mu.Lock()
	l2.entries["old\x00k\x00m"] = &ledgerEntry{Month: "2000-01", KeyID: "k", Model: "m", Requests: 1}
	l2.mu.Unlock()
	if err := l2.Flush(); err != nil {
		t.Fatal(err)
	}
	l3 := NewUsageLedger(dir)
	if len(l3.MonthEntries("2000-01", "", "")) != 0 {
		t.Fatal("old month entry should be pruned by ledgerMaxMonths")
	}
}
