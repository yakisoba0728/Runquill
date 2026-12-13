package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWarmScheduleConfiguration(t *testing.T) {
	window := func(days, from, to string, warm int) string {
		return fmt.Sprintf(`{"days":%q,"from":%q,"to":%q,"warm":%d}`, days, from, to, warm)
	}
	pool := func(extra string, windows ...string) string {
		return `{"default":{"warm":1` + extra + `,"warm_schedule":[` + strings.Join(windows, ",") + `]}}`
	}
	many := make([]string, maxWarmScheduleRules+1)
	for i := range many {
		many[i] = window(weekdayNames[i%7], fmt.Sprintf("%02d:00", i/7), fmt.Sprintf("%02d:30", i/7), 1)
	}
	for _, test := range []struct {
		hosts, pools, err string
	}{
		{pools: pool(`,"warm_timezone":"Asia/Seoul"`, window("mon-fri", "09:00", "18:00", 3), window("", "22:00", "06:00", 0))},
		// Back to back windows, a window across midnight and one that wraps from Saturday to Sunday.
		{pools: pool("", window("mon", "09:00", "12:00", 2), window("mon", "12:00", "09:00", 0), window("sat", "23:00", "01:00", 4))},
		{pools: pool("", window("fri-mon", "00:00", "00:00", 2))}, // 24 hours from each start
		{pools: pool("", window("SAT, Sun", "10:00", "11:00", 2))},
		{pools: pool(`,"warm_timezone":"Asia/Seoul"`)},
		{pools: pool("", window("mon-xyz", "09:00", "18:00", 1)), err: `worker pool "default": warm_schedule rule 1: days must be day names such as mon-fri or sat,sun`},
		{pools: pool("", window("mon", "09:00", "18:00", 1), window("monday", "09:00", "18:00", 1)), err: "warm_schedule rule 2: days must be day names"},
		{pools: pool("", window("mon", "9:00", "18:00", 1)), err: "warm_schedule rule 1: from and to must be times from 00:00 to 23:59"},
		{pools: pool("", window("mon", "09:00", "24:00", 1)), err: "from and to must be times"},
		{pools: pool("", window("mon", "09:00", "18:00", 101)), err: "warm_schedule rule 1: warm must be between 0 and 100"},
		{pools: pool("", window("mon-fri", "09:00", "18:00", 1), window("mon", "17:00", "20:00", 2)), err: "warm_schedule rules 1 and 2 overlap on mon at 17:00"},
		{pools: pool("", window("fri", "22:00", "06:00", 1), window("sat", "05:00", "07:00", 2)), err: "warm_schedule rules 1 and 2 overlap on sat at 05:00"},
		{pools: pool("", window("sat", "23:00", "01:00", 1), window("sun", "00:30", "02:00", 2)), err: "warm_schedule rules 1 and 2 overlap on sun at 00:30"},
		{pools: pool("", window("", "08:00", "08:00", 1), window("wed", "03:00", "04:00", 2)), err: "warm_schedule rules 1 and 2 overlap on wed at 03:00"},
		{pools: pool("", many...), err: "warm_schedule may list at most 32 rules"},
		{pools: pool(`,"warm_timezone":"Mars/Olympus"`), err: `warm_timezone "Mars/Olympus" is not an IANA time zone name such as Asia/Seoul`},
		{pools: pool(`,"warm_timezone":"/etc/localtime"`), err: "is not an IANA time zone name"},
		{pools: pool(`,"warm_timezone":"Local"`), err: "is not an IANA time zone name"},
		{pools: pool(`,"warm_timezone":" UTC"`), err: "is not an IANA time zone name"},
		{pools: pool(`,"warm_timezone":"../../etc/passwd"`), err: "is not an IANA time zone name"},
		{pools: `{"default":{"warm_schedule":[{"from":"09:00","to":"10:00","warm":1,"extra":true}]}}`, err: `unknown field "extra"`},
		// Warm runners only during a window still conflict with a cache and outbound workers; a window of 0 does not.
		{pools: `{"default":{"cache":true,"warm_schedule":[{"from":"09:00","to":"10:00","warm":1}]}}`, err: "warm cannot be combined with cache"},
		{pools: `{"default":{"cache":true,"warm_schedule":[{"from":"09:00","to":"10:00","warm":0}]}}`},
		{hosts: "local,agent://w1", pools: `{"default":{"warm_schedule":[{"from":"09:00","to":"10:00","warm":1}]}}`, err: "not supported on outbound worker agent://w1"},
	} {
		fleet, err := parseDockerFleet("runner:local", cmpOr(test.hosts, "local"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = fleet.configurePools(test.pools)
		if test.err == "" && err != nil || test.err != "" && (err == nil || !strings.Contains(err.Error(), test.err)) {
			t.Errorf("%s: error %v, want %q", test.pools, err, test.err)
		}
		if _, invalid := err.(invalidWarmPoolError); err != nil && !strings.Contains(test.err, "unknown field") && !invalid {
			t.Errorf("%s: %T is not reported as an invalid warm pool", test.pools, err)
		}
	}
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func TestWarmScheduleTarget(t *testing.T) {
	fleet, err := parseDockerFleet("runner:local", "local")
	if err != nil {
		t.Fatal(err)
	}
	pools, err := fleet.configurePools(`{"default":{"warm":1,"warm_timezone":"Asia/Seoul","warm_schedule":[
		{"days":"mon-fri","from":"09:00","to":"18:00","warm":3},
		{"days":"fri","from":"22:00","to":"02:00","warm":0},
		{"days":"sat","from":"12:00","to":"12:00","warm":5}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-14 is a Monday.
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, 12, 14+day, hour, minute, 0, 0, seoul).UTC()
	}
	for _, test := range []struct {
		at        time.Time
		warm      int
		scheduled bool
	}{
		{at(0, 8, 59), 1, false},
		{at(0, 9, 0), 3, true},
		{at(0, 17, 59), 3, true},
		{at(0, 18, 0), 1, false}, // the end is exclusive
		{at(4, 21, 59), 1, false},
		{at(4, 22, 0), 0, true}, // Friday night lowers the target to 0 ...
		{at(5, 1, 59), 0, true}, // ... into Saturday
		{at(5, 2, 0), 1, false},
		{at(5, 12, 0), 5, true},
		{at(6, 11, 59), 5, true}, // a 24-hour window
		{at(6, 12, 0), 1, false},
		{at(6, 23, 0), 1, false}, // Sunday is outside every window
	} {
		warm, scheduled := pools[defaultWorkerPool].warmAt(test.at)
		if warm != test.warm || scheduled != test.scheduled {
			t.Errorf("%s: warm %d scheduled %t, want %d %t", test.at.In(seoul).Format("Mon 15:04"), warm, scheduled, test.warm, test.scheduled)
		}
		if got := fleet.hosts[0].warmAt(test.at); got != test.warm {
			t.Errorf("%s: host target %d, want %d", test.at.In(seoul).Format("Mon 15:04"), got, test.warm)
		}
	}
	// A pool read back from saved settings without configurePools still follows its schedule.
	saved := workerPool{Warm: 1, WarmTimezone: "Asia/Seoul", WarmSchedule: pools[defaultWorkerPool].WarmSchedule}
	if warm, scheduled := saved.warmAt(at(0, 10, 0)); warm != 3 || !scheduled {
		t.Fatalf("unconfigured pool: %d %t", warm, scheduled)
	}
	// The default time zone is UTC.
	utc := workerPool{Warm: 2, WarmSchedule: []warmScheduleRule{{Days: "mon", From: "09:00", To: "10:00", Warm: 7}}}
	if warm, _ := utc.warmAt(time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)); warm != 7 {
		t.Fatalf("UTC window: %d", warm)
	}
	if warm, _ := utc.warmAt(time.Date(2026, 12, 14, 9, 30, 0, 0, seoul)); warm != 2 {
		t.Fatalf("09:30 in Seoul is 00:30 UTC: %d", warm)
	}
}

// Windows follow the wall clock across daylight saving changes.
func TestWarmScheduleDaylightSaving(t *testing.T) {
	schedule := func(from, to string) *warmSchedule {
		t.Helper()
		s, err := compileWarmSchedule(workerPool{WarmTimezone: "America/New_York",
			WarmSchedule: []warmScheduleRule{{Days: "sun", From: from, To: to, Warm: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	utc := func(month, day, hour, minute int) time.Time {
		return time.Date(2026, time.Month(month), day, hour, minute, 0, 0, time.UTC)
	}
	for _, test := range []struct {
		name     string
		from, to string
		at       time.Time
		active   bool
	}{
		// 2026-03-08: 02:00 EST jumps to 03:00 EDT (07:00 UTC).
		{"before the jump", "02:30", "03:30", utc(3, 8, 6, 59), false},
		{"a window starting in the skipped hour begins at the jump", "02:30", "03:30", utc(3, 8, 7, 0), true},
		{"and ends on time", "02:30", "03:30", utc(3, 8, 7, 30), false},
		{"a window inside the skipped hour does not happen", "02:00", "02:30", utc(3, 8, 6, 59), false},
		{"a window inside the skipped hour does not happen after the jump", "02:00", "02:30", utc(3, 8, 7, 0), false},
		// 2026-11-01: 02:00 EDT falls back to 01:00 EST (06:00 UTC), so 01:30 happens twice.
		{"the first 01:30", "01:15", "01:45", utc(11, 1, 5, 30), true},
		{"between the two passes", "01:15", "01:45", utc(11, 1, 5, 50), false},
		{"the repeated 01:30", "01:15", "01:45", utc(11, 1, 6, 30), true},
	} {
		if _, active := schedule(test.from, test.to).target(test.at); active != test.active {
			t.Errorf("%s: active %t, want %t", test.name, active, test.active)
		}
	}
}

// The warm maintenance pass follows the schedule: a window raises the target, and the end of a
// window removes the runners it no longer wants.
func TestWarmMaintenanceFollowsSchedule(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) // Monday
	during, err := compileWarmSchedule(workerPool{WarmSchedule: []warmScheduleRule{{Days: "mon", From: "09:00", To: "18:00", Warm: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	after, err := compileWarmSchedule(workerPool{WarmSchedule: []warmScheduleRule{{Days: "mon", From: "08:00", To: "09:30", Warm: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	capacity := func(warm int) []hostCapacity {
		return []hostCapacity{{dockerHostSnapshot: dockerHostSnapshot{Name: "local", Containers: map[string]string{}, Warm: warm}, Limit: 4}}
	}

	// warm is 0, but the window wants 2: the pass starts one.
	fleet, read := warmTestFleet(t, "", "")
	fleet.hosts[0].warm, fleet.hosts[0].warmSchedule = 0, during
	fleet.maintainWarm(t.Context(), capacity(0), 10, now)
	if creates := calls(read(), "create --name "+warmPrefix); len(creates) != 1 {
		t.Fatalf("window start: creates %q", creates)
	}

	// The window has ended and warm is 0: both idle runners go.
	key := warmKey(t, fleet.hosts[0])
	first, second := warmName(key, now.Add(-20*time.Minute), 1), warmName(key, now.Add(-10*time.Minute), 2)
	fleet, read = warmTestFleet(t, fmt.Sprintf("%s\trunning\n%s\trunning\n", first, second), "")
	fleet.hosts[0].warm, fleet.hosts[0].warmSchedule = 0, after
	fleet.maintainWarm(t.Context(), capacity(2), 10, now)
	log := read()
	var removed []string
	for _, line := range calls(log, "rm -f -v ") {
		removed = append(removed, strings.TrimPrefix(line, "rm -f -v "))
	}
	slices.Sort(removed)
	if !slices.Equal(removed, []string{first, second}) || len(calls(log, "create")) != 0 {
		t.Fatalf("window end: removed %q, log %q", removed, log)
	}

	// With warm 2 outside the window, a window of 1 retires the oldest.
	lower, err := compileWarmSchedule(workerPool{WarmSchedule: []warmScheduleRule{{Days: "mon", From: "09:00", To: "18:00", Warm: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	fleet, read = warmTestFleet(t, fmt.Sprintf("%s\trunning\n%s\trunning\n", first, second), "")
	fleet.hosts[0].warm, fleet.hosts[0].warmSchedule = 2, lower
	fleet.maintainWarm(t.Context(), capacity(2), 10, now)
	if got := calls(read(), "rm -f -v "); !slices.Equal(got, []string{"rm -f -v " + first}) {
		t.Fatalf("lower window: %q", got)
	}
}
