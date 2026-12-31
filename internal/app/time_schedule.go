package app

import (
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// timeScheduleStatus is the API/UI view of the configured busy/off-peak schedule.
type timeScheduleStatus struct {
	Enabled     bool                    `json:"enabled"`
	Mode        string                  `json:"mode"`
	Timezone    string                  `json:"timezone"`
	Windows     []config.ScheduleWindow `json:"windows"`
	Busy        bool                    `json:"busy"`
	State       string                  `json:"state"` // disabled | busy | offPeak
	Now         string                  `json:"now"`
	EvaluatedAt int64                   `json:"evaluatedAt"`
}

func (g *Gateway) nowTime() time.Time {
	if g != nil && g.nowFn != nil {
		return g.nowFn()
	}
	return time.Now()
}

func timeScheduleStatusAt(cfg *config.Config, now time.Time) timeScheduleStatus {
	ts := config.DefaultTimeSchedule()
	if cfg != nil {
		ts = cfg.TimeSchedule
	}
	loc, err := config.LoadScheduleLocation(ts.Timezone)
	if err != nil {
		loc = time.Local
	}
	windows := make([]config.ScheduleWindow, 0, len(ts.Windows))
	for _, w := range ts.Windows {
		windows = append(windows, config.ScheduleWindow{Days: append([]string(nil), w.Days...), Start: w.Start, End: w.End})
	}
	state := "disabled"
	busy := false
	if ts.Enabled {
		busy = ts.IsBusyAt(now)
		if busy {
			state = "busy"
		} else {
			state = "offPeak"
		}
	}
	return timeScheduleStatus{
		Enabled: ts.Enabled, Mode: ts.Mode, Timezone: ts.Timezone, Windows: windows,
		Busy: busy, State: state, Now: now.In(loc).Format("2006-01-02 15:04 MST"), EvaluatedAt: now.UnixMilli(),
	}
}

func (g *Gateway) timeScheduleStatus() timeScheduleStatus {
	return timeScheduleStatusAt(g.Config(), g.nowTime())
}

func (g *Gateway) timeScheduleBusy(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	return cfg.TimeSchedule.IsBusyAt(g.nowTime())
}

// keyModelFilter is the effective model visibility set for /v1/models at a given time.
type keyModelFilter struct {
	Restricted bool
	Allowed    []string
	HasKey     bool
	KeyID      string
	KeyName    string
	Busy       bool
}

func uniqueModelNames(lists ...[]string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, list := range lists {
		for _, raw := range list {
			name := raw
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func newKeyModelFilter(rec APIKeyRecord, busy bool) keyModelFilter {
	f := keyModelFilter{HasKey: true, KeyID: rec.ID, KeyName: rec.Name, Busy: busy}
	if len(rec.Models) == 0 && len(rec.OffPeakModels) == 0 {
		return f
	}
	f.Restricted = true
	if busy {
		// All-day models remain visible; off-peak-only models are hidden.
		f.Allowed = uniqueModelNames(rec.Models)
	} else {
		f.Allowed = uniqueModelNames(rec.Models, rec.OffPeakModels)
	}
	return f
}

func (f keyModelFilter) allowsNames(names ...string) bool {
	if !f.Restricted {
		return true
	}
	for _, n := range names {
		if n != "" && contains(f.Allowed, n) {
			return true
		}
	}
	return false
}

// allowsModel combines the key-side model allowlist with the model-side token schedule.
func (f keyModelFilter) allowsModel(route *config.ModelRoute) bool {
	if route == nil {
		return false
	}
	names := make([]string, 0, 1+len(route.Aliases))
	names = append(names, route.Name)
	names = append(names, route.Aliases...)
	if !f.allowsNames(names...) {
		return false
	}
	allowed, _ := modelTokenAccess(route, f.KeyID, f.KeyName, f.HasKey, f.Busy)
	return allowed
}

// modelTokenAccess evaluates a model's tokenSchedule against the caller's API key ID/name
// and current busy state. Entries may match either API Key ID or API Key name.
// Empty allDayTokens and offPeakTokens means unrestricted.
func modelTokenAccess(route *config.ModelRoute, keyID, keyName string, hasKey, busy bool) (allowed bool, offPeakOnly bool) {
	if route == nil {
		return true, false
	}
	ts := route.TokenSchedule
	if len(ts.AllDayTokens) == 0 && len(ts.OffPeakTokens) == 0 {
		return true, false
	}
	match := func(list []string) bool {
		if !hasKey {
			return false
		}
		for _, raw := range list {
			tok := strings.TrimSpace(raw)
			if tok != "" && (tok == keyID || tok == keyName) {
				return true
			}
		}
		return false
	}
	if match(ts.AllDayTokens) {
		return true, false
	}
	if match(ts.OffPeakTokens) {
		return !busy, true
	}
	return false, false
}

// apiKeyRouteAccess evaluates a key's model lists against the resolved route and
// current busy state. When offPeakOnly is true the model is listed only in
// offPeakModels and the request must be rejected while busy.
func apiKeyRouteAccess(rec APIKeyRecord, route *config.ModelRoute, requested string, busy bool) (allowed bool, offPeakOnly bool) {
	if len(rec.Models) == 0 && len(rec.OffPeakModels) == 0 {
		return true, false
	}
	names := make([]string, 0, 4)
	if route != nil {
		names = append(names, route.Name)
		names = append(names, route.Aliases...)
	}
	if requested != "" {
		names = append(names, requested)
	}
	matches := func(list []string) bool {
		for _, n := range names {
			if n != "" && contains(list, n) {
				return true
			}
		}
		return false
	}
	if matches(rec.Models) {
		return true, false
	}
	if matches(rec.OffPeakModels) {
		return !busy, true
	}
	return false, false
}
