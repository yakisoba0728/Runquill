package app

// A pool's warm_schedule changes how many warm runners each host keeps during weekly windows of
// wall-clock time in the pool's warm_timezone. Outside every window the pool's warm applies.
//
// Windows may not overlap, so at most one sets the target at any moment and the result never
// depends on rule order. A window whose to is earlier than its from ends on the next day, and
// one whose to equals its from lasts 24 hours. days names the days a window starts on.
//
// Windows follow the wall clock: when clocks go forward, a window that starts in the skipped
// hour begins at the jump, and one that lies entirely in it does not happen that day; when clocks
// go back, a window that covers the repeated hour stays active through both passes.

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the manager image and release binaries ship no zoneinfo
)

const (
	maxWarmScheduleRules = 32
	minutesPerDay        = 24 * 60
	minutesPerWeek       = 7 * minutesPerDay
)

// warmScheduleRule is one window of a pool's warm_schedule.
type warmScheduleRule struct {
	// Days lists the days the window starts on, such as "mon-fri" or "sat,sun"; empty means every day.
	Days string `json:"days,omitempty"`
	// From and To are HH:MM in the pool's warm_timezone.
	From string `json:"from"`
	To   string `json:"to"`
	Warm int    `json:"warm"`
}

// warmSchedule is a validated warm_schedule.
type warmSchedule struct {
	location *time.Location
	windows  []warmWindow
}

type warmWindow struct {
	days         [7]bool // indexed by time.Weekday: the days the window starts on
	from, length int     // minutes after midnight, and minutes the window lasts (1 to minutesPerDay)
	warm         int
}

var weekdayNames = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// compileWarmSchedule checks a pool's warm_schedule and warm_timezone. It returns nil without an
// error for a pool without a schedule.
func compileWarmSchedule(pool workerPool) (*warmSchedule, error) {
	location := time.UTC
	if zone := strings.TrimSpace(pool.WarmTimezone); zone != "" {
		loaded, err := time.LoadLocation(zone)
		// LoadLocation also reads a file named by an absolute path; only zone names are accepted.
		if err != nil || zone != pool.WarmTimezone || strings.HasPrefix(zone, "/") || zone == "Local" {
			return nil, fmt.Errorf("warm_timezone %q is not an IANA time zone name such as Asia/Seoul", pool.WarmTimezone)
		}
		location = loaded
	}
	if len(pool.WarmSchedule) == 0 {
		return nil, nil
	}
	if len(pool.WarmSchedule) > maxWarmScheduleRules {
		return nil, fmt.Errorf("warm_schedule may list at most %d rules", maxWarmScheduleRules)
	}
	schedule := &warmSchedule{location: location}
	var week [minutesPerWeek]int8 // 1-based rule number holding each minute of the week
	for i, rule := range pool.WarmSchedule {
		n := i + 1
		days, ok := parseWarmDays(rule.Days)
		if !ok {
			return nil, fmt.Errorf("warm_schedule rule %d: days must be day names such as mon-fri or sat,sun", n)
		}
		from, fromOK := parseClock(rule.From)
		to, toOK := parseClock(rule.To)
		if !fromOK || !toOK {
			return nil, fmt.Errorf("warm_schedule rule %d: from and to must be times from 00:00 to 23:59", n)
		}
		if rule.Warm < 0 || rule.Warm > maxWarmPerHost {
			return nil, fmt.Errorf("warm_schedule rule %d: warm must be between 0 and %d", n, maxWarmPerHost)
		}
		length := (to - from + minutesPerDay) % minutesPerDay
		if length == 0 {
			length = minutesPerDay
		}
		window := warmWindow{days: days, from: from, length: length, warm: rule.Warm}
		for day, starts := range days {
			if !starts {
				continue
			}
			for offset := range length {
				minute := (day*minutesPerDay + from + offset) % minutesPerWeek
				if other := week[minute]; other != 0 {
					return nil, fmt.Errorf("warm_schedule rules %d and %d overlap on %s at %s", other, n,
						weekdayNames[minute/minutesPerDay], formatClock(minute%minutesPerDay))
				}
				week[minute] = int8(n)
			}
		}
		schedule.windows = append(schedule.windows, window)
	}
	return schedule, nil
}

// target is the warm count the schedule sets at now, and whether a window sets it.
func (s *warmSchedule) target(now time.Time) (int, bool) {
	if s == nil {
		return 0, false
	}
	local := now.In(s.location)
	weekday := int(local.Weekday())
	minute := local.Hour()*60 + local.Minute()
	for _, window := range s.windows {
		// A window that contains now started today or, past midnight, yesterday.
		for _, back := range []int{0, 1} {
			day := (weekday - back + 7) % 7
			offset := minute + back*minutesPerDay - window.from
			if window.days[day] && offset >= 0 && offset < window.length {
				return window.warm, true
			}
		}
	}
	return 0, false
}

// maxWarm is the most warm runners a pool keeps per host at any time.
func (p workerPool) maxWarm() int {
	most := p.Warm
	for _, rule := range p.WarmSchedule {
		most = max(most, rule.Warm)
	}
	return most
}

// warmAt is the pool's warm count per host at now: its schedule's window, or warm outside them.
func (p workerPool) warmAt(now time.Time) (int, bool) {
	schedule := p.schedule
	if schedule == nil && len(p.WarmSchedule) > 0 {
		// A pool that did not come through configurePools, such as one read back from saved settings.
		schedule, _ = compileWarmSchedule(p)
	}
	if warm, scheduled := schedule.target(now); scheduled {
		return warm, true
	}
	return p.Warm, false
}

// warmAt is how many warm runners d keeps at now.
func (d docker) warmAt(now time.Time) int {
	if warm, scheduled := d.warmSchedule.target(now); scheduled {
		return warm
	}
	return d.warm
}

// parseWarmDays reads comma-separated day names and ranges such as "mon-fri", "fri-mon" or
// "sat,sun". Empty means every day.
func parseWarmDays(raw string) ([7]bool, bool) {
	var days [7]bool
	if strings.TrimSpace(raw) == "" {
		return [7]bool{true, true, true, true, true, true, true}, true
	}
	for part := range strings.SplitSeq(strings.ToLower(raw), ",") {
		first, last, isRange := strings.Cut(strings.TrimSpace(part), "-")
		start, ok := weekday(first)
		end := start
		if isRange {
			var endOK bool
			end, endOK = weekday(last)
			ok = ok && endOK
		}
		if !ok {
			return days, false
		}
		for day := start; ; day = (day + 1) % 7 {
			days[day] = true
			if day == end {
				break
			}
		}
	}
	return days, true
}

func weekday(name string) (int, bool) {
	for i, day := range weekdayNames {
		if strings.TrimSpace(name) == day {
			return i, true
		}
	}
	return 0, false
}

// parseClock reads HH:MM on a 24-hour clock as minutes after midnight.
func parseClock(raw string) (int, bool) {
	hours, minutes, ok := strings.Cut(raw, ":")
	if !ok || len(hours) != 2 || len(minutes) != 2 {
		return 0, false
	}
	h, err := strconv.Atoi(hours)
	m, err2 := strconv.Atoi(minutes)
	if err != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func formatClock(minute int) string {
	return fmt.Sprintf("%02d:%02d", minute/60, minute%60)
}

// describeWarmSchedule summarizes a pool's warm settings for doctor.
func describeWarmSchedule(pool workerPool) string {
	if len(pool.WarmSchedule) == 0 {
		return fmt.Sprintf("warm=%d per host", pool.Warm)
	}
	parts := make([]string, len(pool.WarmSchedule))
	for i, rule := range pool.WarmSchedule {
		days := rule.Days
		if strings.TrimSpace(days) == "" {
			days = "daily"
		}
		parts[i] = fmt.Sprintf("%s %s-%s=%d", days, rule.From, rule.To, rule.Warm)
	}
	zone := pool.WarmTimezone
	if zone == "" {
		zone = "UTC"
	}
	return fmt.Sprintf("warm=%d per host, %s (%s)", pool.Warm, strings.Join(parts, ", "), zone)
}
