package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The daily digest. A panel channel with a digest receives, at its local
// time each day, the last day's jobs and success rate, wait p95, incidents
// opened and resolved, cost when rates are set, the three repositories that
// waited longest, and the messages its quiet hours held back. The day runs
// from the previous digest time to this one on the wall clock, so it lasts
// 23 or 25 hours across a DST change.

const notifyDigestKind notifyKind = "digest"

const notifyDigestSchema = `
CREATE TABLE IF NOT EXISTS notify_digests (
    channel INTEGER PRIMARY KEY,
    sent_at INTEGER NOT NULL
);`

// notifyDigestSettings is a channel's daily digest time.
type notifyDigestSettings struct {
	At       string `json:"at"`
	Timezone string `json:"timezone,omitempty"`
}

// compile checks the settings with the warm_schedule parser and returns the time zone and minute of the day.
func (d notifyDigestSettings) compile() (*time.Location, int, error) {
	schedule, err := compileWarmSchedule(workerPool{WarmTimezone: d.Timezone,
		WarmSchedule: []warmScheduleRule{{From: d.At, To: d.At, Warm: 1}}})
	minute, ok := parseClock(d.At)
	if err != nil || schedule == nil || !ok {
		return nil, 0, errNotifyDigest
	}
	return schedule.location, minute, nil
}

// period returns the digest day that ended last at or before now.
func (d notifyDigestSettings) period(now time.Time) (from, to time.Time, err error) {
	location, minute, err := d.compile()
	if err != nil {
		return from, to, err
	}
	local := now.In(location)
	at := func(day int) time.Time {
		return time.Date(local.Year(), local.Month(), day, minute/60, minute%60, 0, 0, location)
	}
	to = at(local.Day())
	if to.After(now) {
		to = at(local.Day() - 1)
	}
	from = time.Date(to.Year(), to.Month(), to.Day()-1, minute/60, minute%60, 0, 0, location)
	return from, to, nil
}

// notifyDigest is what a digest reports.
type notifyDigest struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Timezone string    `json:"timezone"`
	Jobs     int64     `json:"jobs"`
	// SuccessRate is the share of jobs GitHub concluded as success, of those with a success or failure conclusion.
	SuccessRate       *float64                 `json:"success_rate,omitempty"`
	WaitP95Seconds    int64                    `json:"wait_p95_seconds"`
	IncidentsOpened   int                      `json:"incidents_opened"`
	IncidentsResolved int                      `json:"incidents_resolved"`
	Cost              *float64                 `json:"cost,omitempty"`
	Currency          string                   `json:"currency,omitempty"`
	SlowRepositories  []notifyDigestRepository `json:"slow_repositories"`
	Held              int                      `json:"held"`
}

type notifyDigestRepository struct {
	Repository     string `json:"repository"`
	Jobs           int64  `json:"jobs"`
	WaitP95Seconds int64  `json:"wait_p95_seconds"`
}

// digests sends each channel's digest once its time has passed. A channel
// seen for the first time starts with its next digest.
func (w *alertWatch) digests(ctx context.Context, now time.Time) error {
	n := w.deps.notify
	for _, t := range n.digestTargets() {
		from, to, err := t.settings.Digest.period(now)
		if err != nil {
			continue
		}
		var sent int64
		err = n.db.QueryRowContext(ctx, "SELECT sent_at FROM notify_digests WHERE channel = ?", t.id).Scan(&sent)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = n.db.ExecContext(ctx, "INSERT INTO notify_digests (channel, sent_at) VALUES (?, ?)", t.id, to.Unix())
			if err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if sent >= to.Unix() {
			continue
		}
		// Record the digest first, so a failure below skips a day rather than repeating one.
		if _, err := n.db.ExecContext(ctx, "UPDATE notify_digests SET sent_at = ? WHERE channel = ?", to.Unix(), t.id); err != nil {
			return err
		}
		digest, err := w.digest(ctx, from, to)
		if err != nil {
			return err
		}
		digest.Timezone = cmp.Or(t.settings.Digest.Timezone, "UTC")
		held, err := n.takeHeld(ctx, t.id)
		if err != nil {
			return err
		}
		digest.Held = len(held)
		msg := notifyMessage{Event: notifyDigestKind, Kind: string(notifyDigestKind), Severity: severityInfo, Time: to.UTC(),
			Digest: &digest, Batch: held}
		if _, err := n.enqueue(ctx, msg, []notifyQueued{{channel: t.id, at: time.Now()}}); err != nil {
			return err
		}
		n.signal()
	}
	return nil
}

// digestTargets lists the enabled panel channels with a digest.
func (n *notifier) digestTargets() []*notifyTarget {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []*notifyTarget
	for _, t := range n.targetsLocked() {
		if t.id != 0 && t.enabled && t.channel != nil && t.settings.Digest != nil {
			out = append(out, t)
		}
	}
	return out
}

// digest reads the jobs that finished and the incidents that opened and closed in [from, to).
func (w *alertWatch) digest(ctx context.Context, from, to time.Time) (notifyDigest, error) {
	digest := notifyDigest{From: from.UTC(), To: to.UTC(), SlowRepositories: []notifyDigestRepository{}}
	db := w.deps.notify.db
	if err := db.QueryRowContext(ctx, `SELECT
        (SELECT count(*) FROM incidents WHERE opened_at >= ? AND opened_at < ?),
        (SELECT count(*) FROM incidents WHERE resolved_at >= ? AND resolved_at < ?)`,
		from.Unix(), to.Unix(), from.Unix(), to.Unix()).Scan(&digest.IncidentsOpened, &digest.IncidentsResolved); err != nil {
		return digest, err
	}
	if w.deps.queue == nil {
		return digest, nil
	}
	var pools workerPools
	var cost *usageCost
	if w.deps.operations != nil {
		state := w.deps.operations.current.Load()
		pools, cost = state.runners.pools, state.policy.UsageCost
	}
	rows, err := w.deps.queue.QueryContext(ctx, `SELECT `+usageJobColumns+` FROM jobs
        WHERE phase = ? AND changed_at >= ? AND changed_at < ? LIMIT ?`, completed, from.Unix(), to.Unix(), usageRawLimit)
	if err != nil {
		return digest, err
	}
	finished, err := scanUsageRows(rows)
	if err != nil {
		return digest, err
	}
	var totals usageTotals
	repositories := make(map[string]*usageTotals)
	for _, r := range finished {
		s := r.sample(pools)
		totals.add(s)
		totals.price(cost, s.pool, s.runnerSeconds, float64((s.runnerSeconds+59)/60))
		if repositories[s.repository] == nil {
			repositories[s.repository] = &usageTotals{}
		}
		repositories[s.repository].add(s)
	}
	totals.finish()
	totals.finishCost(cost)
	digest.Jobs, digest.WaitP95Seconds, digest.Cost = totals.Jobs, totals.WaitP95Seconds, totals.Cost
	if cost != nil && totals.Cost != nil {
		digest.Currency = cost.Currency
	}
	if concluded := totals.GitHubSucceeded + totals.GitHubFailed; concluded > 0 {
		rate := float64(totals.GitHubSucceeded) / float64(concluded)
		digest.SuccessRate = &rate
	}
	for name, t := range repositories {
		t.finish()
		if t.WaitCount > 0 {
			digest.SlowRepositories = append(digest.SlowRepositories, notifyDigestRepository{Repository: name, Jobs: t.Jobs,
				WaitP95Seconds: t.WaitP95Seconds})
		}
	}
	slices.SortFunc(digest.SlowRepositories, func(a, b notifyDigestRepository) int {
		return cmp.Or(cmp.Compare(b.WaitP95Seconds, a.WaitP95Seconds), strings.Compare(a.Repository, b.Repository))
	})
	digest.SlowRepositories = digest.SlowRepositories[:min(3, len(digest.SlowRepositories))]
	return digest, nil
}

// digestText renders a digest, with the messages quiet hours held back.
func (m notifyMessage) digestText(locale, detail string) notifyText {
	d := m.Digest
	ko := locale == notifyLocaleKorean
	pick := func(en, kr string) string {
		if ko {
			return kr
		}
		return en
	}
	day := d.To
	if location, err := time.LoadLocation(d.Timezone); err == nil {
		day = d.To.In(location)
	}
	title := pick("Daily digest: ", "일간 요약: ") + day.Format("2006-01-02 15:04 MST")
	jobs := pick(fmt.Sprintf("Jobs: %d", d.Jobs), fmt.Sprintf("작업: %d개", d.Jobs))
	if d.SuccessRate != nil {
		jobs += pick(fmt.Sprintf(", %s succeeded", percent(*d.SuccessRate)), fmt.Sprintf(", 성공률 %s", percent(*d.SuccessRate)))
	}
	lines := []string{jobs,
		pick("Wait p95: ", "대기 p95: ") + notifyDuration(time.Duration(d.WaitP95Seconds)*time.Second, locale),
		pick(fmt.Sprintf("Incidents: %d opened, %d resolved", d.IncidentsOpened, d.IncidentsResolved),
			fmt.Sprintf("인시던트: %d건 열림, %d건 해결", d.IncidentsOpened, d.IncidentsResolved))}
	if d.Cost != nil {
		lines = append(lines, pick("Cost: ", "비용: ")+strings.TrimSpace(formatMoney(*d.Cost, d.Currency)+" "+d.Currency))
	}
	if len(d.SlowRepositories) > 0 {
		parts := make([]string, 0, len(d.SlowRepositories))
		for _, r := range d.SlowRepositories {
			parts = append(parts, r.Repository+" "+notifyDuration(time.Duration(r.WaitP95Seconds)*time.Second, locale))
		}
		lines = append(lines, pick("Longest waits (p95): ", "대기가 가장 긴 저장소(p95): ")+strings.Join(parts, ", "))
	}
	if len(m.Batch) > 0 {
		lines = append(lines, "", pick("Held during quiet hours: ", "조용한 시간에 보류한 알림: ")+strconv.Itoa(len(m.Batch)))
		lines = append(lines, m.batchText(locale, detail).Summary)
	}
	return notifyText{Title: title, Summary: strings.Join(lines, "\n")}
}
