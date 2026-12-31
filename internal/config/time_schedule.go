package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// TimeScheduleModeBusy means the windows list defines busy periods; all other time is off-peak.
	TimeScheduleModeBusy = "busy"
	// TimeScheduleModeOffPeak means the windows list defines off-peak periods; all other time is busy.
	TimeScheduleModeOffPeak = "offPeak"
)

var (
	scheduleDayOrder = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	scheduleDayIndex = map[string]int{"mon": 0, "tue": 1, "wed": 2, "thu": 3, "fri": 4, "sat": 5, "sun": 6}
	scheduleClockRe  = regexp.MustCompile(`^([0-9]{1,2}):([0-9]{2})$`)
)

// ScheduleWindow is one recurring weekly window, for example Mon-Fri 09:00-18:00.
// If End is earlier than Start the window crosses midnight and applies to the
// next day until End (for example Fri 22:00-06:00 covers Sat 00:00-06:00).
type ScheduleWindow struct {
	Days  []string `json:"days"`
	Start string   `json:"start"`
	End   string   `json:"end"`
}

// TimeScheduleConfig defines a recurring weekly busy/off-peak schedule.
// When Enabled is false the gateway treats every time as off-peak (no
// off-peak-only restriction is applied).
type TimeScheduleConfig struct {
	Enabled  bool             `json:"enabled"`
	Timezone string           `json:"timezone"`
	Mode     string           `json:"mode"`
	Windows  []ScheduleWindow `json:"windows"`
}

func DefaultTimeSchedule() TimeScheduleConfig {
	return TimeScheduleConfig{Enabled: false, Timezone: "Local", Mode: TimeScheduleModeBusy, Windows: []ScheduleWindow{}}
}

// NormalizeScheduleDay maps day names (mon/monday, case-insensitive) to the
// canonical three-letter lowercase form.
func NormalizeScheduleDay(day string) (string, bool) {
	d := strings.ToLower(strings.TrimSpace(day))
	switch d {
	case "mon", "monday":
		return "mon", true
	case "tue", "tues", "tuesday":
		return "tue", true
	case "wed", "wednesday":
		return "wed", true
	case "thu", "thur", "thurs", "thursday":
		return "thu", true
	case "fri", "friday":
		return "fri", true
	case "sat", "saturday":
		return "sat", true
	case "sun", "sunday":
		return "sun", true
	}
	return "", false
}

func parseScheduleClock(s string) (int, string, error) {
	raw := strings.TrimSpace(s)
	m := scheduleClockRe.FindStringSubmatch(raw)
	if m == nil {
		return 0, raw, fmt.Errorf("时间格式应为 HH:MM")
	}
	h, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	if h < 0 || h > 23 || min < 0 || min > 59 {
		return 0, raw, fmt.Errorf("时间必须在 00:00-23:59 之间")
	}
	return h*60 + min, fmt.Sprintf("%02d:%02d", h, min), nil
}

// LoadScheduleLocation resolves a schedule timezone. Supported values:
// empty/Local (server local timezone), UTC, fixed offsets such as "+08:00",
// "UTC+8" or "GMT-05:30", and IANA names when the host has timezone data.
func LoadScheduleLocation(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" || strings.EqualFold(tz, "local") {
		return time.Local, nil
	}
	if strings.EqualFold(tz, "utc") || strings.EqualFold(tz, "gmt") {
		return time.UTC, nil
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc, nil
	}
	s := tz
	upper := strings.ToUpper(s)
	if strings.HasPrefix(upper, "UTC") || strings.HasPrefix(upper, "GMT") {
		s = s[3:]
	}
	if s == "" {
		return time.UTC, nil
	}
	if s[0] != '+' && s[0] != '-' {
		return nil, fmt.Errorf("无效时区（可用 Local、UTC、+08:00 或 Asia/Shanghai）")
	}
	sign := 1
	if s[0] == '-' {
		sign = -1
	}
	body := s[1:]
	parts := strings.SplitN(body, ":", 2)
	if len(parts) > 2 || parts[0] == "" {
		return nil, fmt.Errorf("无效的固定时区偏移（应为 ±HH:MM）")
	}
	hh, err := strconv.Atoi(parts[0])
	if err != nil || hh < 0 || hh > 14 {
		return nil, fmt.Errorf("时区偏移小时必须在 0-14 之间")
	}
	mm := 0
	if len(parts) == 2 {
		mm, err = strconv.Atoi(parts[1])
		if err != nil || mm < 0 || mm > 59 {
			return nil, fmt.Errorf("时区偏移分钟必须在 0-59 之间")
		}
	}
	if hh*60+mm > 14*60 {
		return nil, fmt.Errorf("时区偏移不能超过 14 小时")
	}
	offset := sign * (hh*3600 + mm*60)
	name := fmt.Sprintf("UTC%+03d:%02d", sign*hh, mm)
	return time.FixedZone(name, offset), nil
}

func normalizeTimeSchedule(raw any) (TimeScheduleConfig, []string) {
	out := DefaultTimeSchedule()
	if raw == nil {
		return out, nil
	}
	src, ok := isMap(raw)
	if !ok {
		return out, []string{"timeSchedule 必须是对象"}
	}
	var errs []string
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if v := strings.TrimSpace(toStr(src["timezone"])); v != "" {
		out.Timezone = v
	}
	if v := strings.TrimSpace(toStr(src["mode"])); v != "" {
		switch strings.ToLower(v) {
		case "busy", "peak", "busyhours", "busy_hours":
			out.Mode = TimeScheduleModeBusy
		case "offpeak", "off_peak", "off-peak", "offhours", "off_hours":
			out.Mode = TimeScheduleModeOffPeak
		default:
			out.Mode = v
		}
	}
	if rawWindows, exists := src["windows"]; exists && rawWindows != nil {
		arr, ok := rawWindows.([]any)
		if !ok {
			errs = append(errs, "timeSchedule.windows 必须是数组")
		} else {
			windows := make([]ScheduleWindow, 0, len(arr))
			for i, item := range arr {
				label := fmt.Sprintf("忙闲时第 %d 个时段", i+1)
				m, ok := isMap(item)
				if !ok {
					errs = append(errs, label+"必须是对象")
					continue
				}
				w := ScheduleWindow{}
				daysRaw, ok := m["days"].([]any)
				if !ok {
					errs = append(errs, label+"的 days 必须是非空数组（mon-sun）")
				} else {
					seen := map[string]bool{}
					for _, dv := range daysRaw {
						rawDay := strings.TrimSpace(toStr(dv))
						day, ok := NormalizeScheduleDay(rawDay)
						if !ok {
							errs = append(errs, fmt.Sprintf("%s包含无效星期：%s（可用 mon,tue,wed,thu,fri,sat,sun）", label, rawDay))
							continue
						}
						if !seen[day] {
							seen[day] = true
							w.Days = append(w.Days, day)
						}
					}
					if len(w.Days) == 0 {
						errs = append(errs, label+"至少需要选择一天")
					}
				}
				startRaw := strings.TrimSpace(toStr(m["start"]))
				endRaw := strings.TrimSpace(toStr(m["end"]))
				sm, startNorm, serr := parseScheduleClock(startRaw)
				em, endNorm, eerr := parseScheduleClock(endRaw)
				if serr != nil {
					errs = append(errs, fmt.Sprintf("%s的开始%s", label, serr.Error()))
				}
				if eerr != nil {
					errs = append(errs, fmt.Sprintf("%s的结束%s", label, eerr.Error()))
				}
				if serr == nil && eerr == nil && sm == em {
					errs = append(errs, label+"的开始与结束时间不能相同")
				}
				w.Start = startNorm
				w.End = endNorm
				windows = append(windows, w)
			}
			out.Windows = windows
		}
	}
	return out, errs
}

func validateTimeSchedule(c TimeScheduleConfig) []string {
	var errs []string
	if c.Mode != TimeScheduleModeBusy && c.Mode != TimeScheduleModeOffPeak {
		errs = append(errs, "timeSchedule.mode 必须是 busy 或 offPeak")
	}
	if _, err := LoadScheduleLocation(c.Timezone); err != nil {
		errs = append(errs, "timeSchedule.timezone "+err.Error())
	}
	if len(c.Windows) > 50 {
		errs = append(errs, "忙闲时最多配置 50 个时段")
	}
	if c.Enabled && len(c.Windows) == 0 {
		errs = append(errs, "启用忙闲时后至少需要一个时段")
	}
	for i, w := range c.Windows {
		label := fmt.Sprintf("忙闲时第 %d 个时段", i+1)
		if len(w.Days) == 0 {
			errs = append(errs, label+"至少需要选择一天")
		}
		seen := map[string]bool{}
		for _, d := range w.Days {
			day, ok := NormalizeScheduleDay(d)
			if !ok {
				errs = append(errs, fmt.Sprintf("%s包含无效星期：%s", label, d))
				continue
			}
			if seen[day] {
				errs = append(errs, fmt.Sprintf("%s包含重复星期：%s", label, d))
			}
			seen[day] = true
		}
		sm, _, serr := parseScheduleClock(w.Start)
		em, _, eerr := parseScheduleClock(w.End)
		if serr != nil {
			errs = append(errs, fmt.Sprintf("%s的开始%s", label, serr.Error()))
		}
		if eerr != nil {
			errs = append(errs, fmt.Sprintf("%s的结束%s", label, eerr.Error()))
		}
		if serr == nil && eerr == nil && sm == em {
			errs = append(errs, label+"的开始与结束时间不能相同")
		}
	}
	return errs
}

func scheduleHasDay(days []string, idx int) bool {
	for _, d := range days {
		if day, ok := NormalizeScheduleDay(d); ok {
			if i, ok := scheduleDayIndex[day]; ok && i == idx {
				return true
			}
		}
	}
	return false
}

func scheduleWindowActive(w ScheduleWindow, t time.Time) bool {
	sm, _, err1 := parseScheduleClock(w.Start)
	em, _, err2 := parseScheduleClock(w.End)
	if err1 != nil || err2 != nil || sm == em {
		return false
	}
	idx := (int(t.Weekday()) + 6) % 7 // Monday=0 ... Sunday=6
	cur := t.Hour()*60 + t.Minute()
	if sm < em {
		return scheduleHasDay(w.Days, idx) && cur >= sm && cur < em
	}
	prev := (idx + 6) % 7
	return (scheduleHasDay(w.Days, idx) && cur >= sm) || (scheduleHasDay(w.Days, prev) && cur < em)
}

// IsBusyAt reports whether t falls in a busy period. A disabled schedule always
// returns false (treated as off-peak, so off-peak-only rules do not restrict).
func (c TimeScheduleConfig) IsBusyAt(t time.Time) bool {
	if !c.Enabled {
		return false
	}
	loc, err := LoadScheduleLocation(c.Timezone)
	if err != nil {
		loc = time.Local
	}
	lt := t.In(loc)
	inWindows := false
	for _, w := range c.Windows {
		if scheduleWindowActive(w, lt) {
			inWindows = true
			break
		}
	}
	if c.Mode == TimeScheduleModeOffPeak {
		return !inWindows
	}
	return inWindows
}

// IsOffPeakAt is the inverse of IsBusyAt for enabled schedules; disabled
// schedules are treated as off-peak.
func (c TimeScheduleConfig) IsOffPeakAt(t time.Time) bool {
	return !c.IsBusyAt(t)
}
