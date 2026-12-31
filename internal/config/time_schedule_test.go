package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNormalizeTimeScheduleAndConfigValidation(t *testing.T) {
	base := func(ts any) map[string]any {
		return map[string]any{
			"upstreams":    []any{},
			"models":       []any{},
			"timeSchedule": ts,
		}
	}
	// defaults when omitted
	cfg, err := NormalizeConfig(base(nil))
	if err != nil {
		t.Fatalf("default timeSchedule should normalize: %v", err)
	}
	if cfg.TimeSchedule.Enabled || cfg.TimeSchedule.Mode != TimeScheduleModeBusy || cfg.TimeSchedule.Timezone != "Local" {
		t.Fatalf("unexpected defaults: %+v", cfg.TimeSchedule)
	}

	cfg, err = NormalizeConfig(base(map[string]any{
		"enabled":  true,
		"timezone": "+08:00",
		"mode":     "off_peak",
		"windows": []any{
			map[string]any{"days": []any{"Monday", "tue", "TUE"}, "start": "9:00", "end": "18:30"},
			map[string]any{"days": []any{"fri"}, "start": "22:00", "end": "06:00"},
		},
	}))
	if err != nil {
		t.Fatalf("valid setup should normalize: %v", err)
	}
	ts := cfg.TimeSchedule
	if !ts.Enabled || ts.Mode != TimeScheduleModeOffPeak || ts.Timezone != "+08:00" || len(ts.Windows) != 2 {
		t.Fatalf("unexpected normalized schedule: %+v", ts)
	}
	if got := strings.Join(ts.Windows[0].Days, ","); got != "mon,tue" {
		t.Fatalf("days not normalized/deduped: %q", got)
	}
	if ts.Windows[0].Start != "09:00" || ts.Windows[0].End != "18:30" {
		t.Fatalf("clock not normalized: %+v", ts.Windows[0])
	}
	// JSON round trip keeps canonical values.
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	if !strings.Contains(string(raw), `"timeSchedule"`) || !strings.Contains(string(raw), `"09:00"`) {
		t.Fatalf("marshaled config missing schedule: %s", raw)
	}

	badCases := []struct {
		name string
		ts   any
		want string
	}{
		{"not object", "busy", "timeSchedule 必须是对象"},
		{"windows not array", map[string]any{"windows": "x"}, "timeSchedule.windows 必须是数组"},
		{"enabled without windows", map[string]any{"enabled": true, "windows": []any{}}, "启用忙闲时后至少需要一个时段"},
		{"bad mode", map[string]any{"mode": "sometimes"}, "timeSchedule.mode 必须是 busy 或 offPeak"},
		{"bad day", map[string]any{"windows": []any{map[string]any{"days": []any{"funday"}, "start": "09:00", "end": "10:00"}}}, "无效星期"},
		{"empty days", map[string]any{"windows": []any{map[string]any{"days": []any{}, "start": "09:00", "end": "10:00"}}}, "至少需要选择一天"},
		{"bad time", map[string]any{"windows": []any{map[string]any{"days": []any{"mon"}, "start": "25:00", "end": "10:00"}}}, "00:00-23:59"},
		{"equal time", map[string]any{"windows": []any{map[string]any{"days": []any{"mon"}, "start": "09:00", "end": "09:00"}}}, "开始与结束时间不能相同"},
		{"bad timezone", map[string]any{"timezone": "Mars/Olympus"}, "timeSchedule.timezone"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NormalizeConfig(base(tc.ts))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestTimeScheduleIsBusyAt(t *testing.T) {
	mon10 := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC) // Monday
	tue10 := time.Date(2026, 1, 6, 10, 0, 0, 0, time.UTC)
	mon0859 := time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)
	mon1800 := time.Date(2026, 1, 5, 18, 0, 0, 0, time.UTC)

	busy := TimeScheduleConfig{
		Enabled: true, Timezone: "UTC", Mode: TimeScheduleModeBusy,
		Windows: []ScheduleWindow{{Days: []string{"mon"}, Start: "09:00", End: "18:00"}},
	}
	if !busy.IsBusyAt(mon10) || busy.IsBusyAt(mon0859) || busy.IsBusyAt(mon1800) || busy.IsBusyAt(tue10) {
		t.Fatalf("busy-mode evaluation wrong: mon10=%v mon0859=%v mon1800=%v tue10=%v",
			busy.IsBusyAt(mon10), busy.IsBusyAt(mon0859), busy.IsBusyAt(mon1800), busy.IsBusyAt(tue10))
	}

	offMode := TimeScheduleConfig{
		Enabled: true, Timezone: "UTC", Mode: TimeScheduleModeOffPeak,
		Windows: []ScheduleWindow{{Days: []string{"mon"}, Start: "20:00", End: "23:00"}},
	}
	mon21 := time.Date(2026, 1, 5, 21, 0, 0, 0, time.UTC)
	if offMode.IsBusyAt(mon21) || !offMode.IsBusyAt(mon10) || !offMode.IsBusyAt(tue10) {
		t.Fatalf("off-peak-mode evaluation wrong: mon21=%v mon10=%v tue10=%v",
			offMode.IsBusyAt(mon21), offMode.IsBusyAt(mon10), offMode.IsBusyAt(tue10))
	}

	// Overnight window Fri 22:00-06:00 covers Fri >=22:00 and Sat <06:00.
	overnight := TimeScheduleConfig{
		Enabled: true, Timezone: "UTC", Mode: TimeScheduleModeBusy,
		Windows: []ScheduleWindow{{Days: []string{"fri"}, Start: "22:00", End: "06:00"}},
	}
	fri2159 := time.Date(2026, 1, 9, 21, 59, 0, 0, time.UTC)
	fri2300 := time.Date(2026, 1, 9, 23, 0, 0, 0, time.UTC)
	sat0530 := time.Date(2026, 1, 10, 5, 30, 0, 0, time.UTC)
	sat0600 := time.Date(2026, 1, 10, 6, 0, 0, 0, time.UTC)
	if overnight.IsBusyAt(fri2159) || !overnight.IsBusyAt(fri2300) || !overnight.IsBusyAt(sat0530) || overnight.IsBusyAt(sat0600) {
		t.Fatalf("overnight evaluation wrong: %v %v %v %v",
			overnight.IsBusyAt(fri2159), overnight.IsBusyAt(fri2300), overnight.IsBusyAt(sat0530), overnight.IsBusyAt(sat0600))
	}

	// Fixed offset timezone: 01:30 UTC == 09:30 UTC+08:00 on Monday.
	offset := TimeScheduleConfig{
		Enabled: true, Timezone: "+08:00", Mode: TimeScheduleModeBusy,
		Windows: []ScheduleWindow{{Days: []string{"mon"}, Start: "09:00", End: "10:00"}},
	}
	utc0130 := time.Date(2026, 1, 5, 1, 30, 0, 0, time.UTC)
	utc0200 := time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC)
	if !offset.IsBusyAt(utc0130) || offset.IsBusyAt(utc0200) {
		t.Fatalf("fixed offset evaluation wrong: %v %v", offset.IsBusyAt(utc0130), offset.IsBusyAt(utc0200))
	}

	disabled := busy
	disabled.Enabled = false
	if disabled.IsBusyAt(mon10) || !disabled.IsOffPeakAt(mon10) {
		t.Fatalf("disabled schedule should always be off-peak")
	}

	if _, err := LoadScheduleLocation("+14:30"); err == nil {
		t.Fatalf("offset beyond 14h should fail")
	}
	if loc, err := LoadScheduleLocation("UTC+8"); err != nil || loc == nil {
		t.Fatalf("UTC+8 should parse: %v", err)
	}
}
