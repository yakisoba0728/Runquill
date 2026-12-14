package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Batching and quiet hours. A panel channel sends at most one message per
// batch window: the first event goes out at once, and the events of the next
// window wait for its end and go out together as one "batch" message, which
// each channel renders in its own format. RUNQUILL_NOTIFY_URL keeps one
// message per event. notify_batches keeps when each channel's latest batch
// goes out, so a restart inside a window does not send an extra message.
//
// During a channel's quiet hours only critical messages are sent; the others
// are held in notify_held and go out in the channel's next daily digest, or as
// one batch when the quiet hours end if the channel has no digest.

const (
	notifyBatchKind notifyKind = "batch"
	// notifyBatchWindow is the default gap between two messages on one channel.
	notifyBatchWindow = 30 * time.Second
	// notifyBatchMax is the most deliveries one batch message carries.
	notifyBatchMax = 20
	// notifyBatchLines is how many events a batch lists before "and N more".
	notifyBatchLines = 10
	// notifyHeldMax is the most held messages a channel keeps; older ones are dropped.
	notifyHeldMax = 500
)

const notifyHeldSchema = `
CREATE TABLE IF NOT EXISTS notify_held (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    channel INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS notify_held_channel ON notify_held(channel, id);`

// notifyBatchSchema keeps n.batches across restarts: at is in Unix milliseconds.
const notifyBatchSchema = `
CREATE TABLE IF NOT EXISTS notify_batches (
    channel INTEGER PRIMARY KEY,
    at INTEGER NOT NULL
);`

// loadNotifyBatches reads when each channel's latest batch goes out.
func loadNotifyBatches(ctx context.Context, db *sql.DB) (map[int64]time.Time, error) {
	rows, err := db.QueryContext(ctx, "SELECT channel, at FROM notify_batches")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batches := make(map[int64]time.Time)
	for rows.Next() {
		var channel, at int64
		if err := rows.Scan(&channel, &at); err != nil {
			return nil, err
		}
		batches[channel] = time.UnixMilli(at)
	}
	return batches, rows.Err()
}

// notifyQuietHours is a channel's daily quiet time, in the warm_schedule format.
type notifyQuietHours struct {
	Days     string `json:"days,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
	Timezone string `json:"timezone,omitempty"`
}

func (q notifyQuietHours) compile() (*warmSchedule, error) {
	return compileWarmSchedule(workerPool{WarmTimezone: q.Timezone,
		WarmSchedule: []warmScheduleRule{{Days: q.Days, From: q.From, To: q.To, Warm: 1}}})
}

// quietAt reports whether the channel is in its quiet hours at now.
func (t *notifyTarget) quietAt(now time.Time) bool {
	if t.quiet == nil {
		return false
	}
	_, quiet := t.quiet.target(now)
	return quiet
}

// batchAtLocked returns when a delivery to channel queued at wall should be
// sent: at once if the channel sent nothing in the last window, otherwise
// with the batch that goes out at the window's end.
func (n *notifier) batchAtLocked(channel int64, wall time.Time) time.Time {
	if channel == 0 || n.cfg.BatchWindow <= 0 {
		return wall
	}
	if n.batches == nil {
		n.batches = make(map[int64]time.Time)
	}
	last := n.batches[channel]
	if wall.Before(last) {
		return last
	}
	at := wall
	if next := last.Add(n.cfg.BatchWindow); next.After(at) {
		at = next
	}
	n.batches[channel] = at
	return at
}

// newBatchMessage joins messages, and the events of batches among them, into one batch.
func newBatchMessage(msgs []notifyMessage) notifyMessage {
	batch := notifyMessage{Event: notifyBatchKind, Kind: string(notifyBatchKind), Severity: severityInfo, Resolved: true}
	for _, m := range msgs {
		items := m.Batch
		if len(items) == 0 {
			items = []notifyMessage{m}
		}
		for _, item := range items {
			batch.Batch = append(batch.Batch, item)
			if !item.Resolved {
				if batch.Resolved || severityRank(item.Severity) > severityRank(batch.Severity) {
					batch.Severity = item.Severity
				}
				batch.Resolved = false
			}
			if item.Time.After(batch.Time) {
				batch.Time = item.Time
			}
		}
	}
	if len(msgs) > 0 {
		batch.Delivery = msgs[0].Delivery
	}
	return batch
}

// batchText renders a batch: one line per event, newest last.
func (m notifyMessage) batchText(locale, detail string) notifyText {
	ko := locale == notifyLocaleKorean
	title := fmt.Sprintf("%d notifications", len(m.Batch))
	if ko {
		title = fmt.Sprintf("알림 %d건", len(m.Batch))
	}
	lines := make([]string, 0, notifyBatchLines+1)
	for i, item := range m.Batch {
		if i == notifyBatchLines {
			more := strconv.Itoa(len(m.Batch) - notifyBatchLines)
			if ko {
				lines = append(lines, "… 외 "+more+"건")
			} else {
				lines = append(lines, "… and "+more+" more")
			}
			break
		}
		text := item.text(locale, detail)
		line := item.Badge() + " " + text.Title
		if text.Summary != "" {
			line += " — " + text.Summary
		}
		lines = append(lines, line)
	}
	return notifyText{Title: title, Summary: strings.Join(lines, "\n")}
}

// hold keeps msg for the channels in their quiet hours.
func (n *notifier) hold(ctx context.Context, msg notifyMessage, channels []int64, now time.Time) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, channel := range channels {
		if _, err := tx.ExecContext(ctx, "INSERT INTO notify_held (channel, created_at, message) VALUES (?, ?, ?)",
			channel, now.Unix(), body); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM notify_held WHERE channel = ? AND id <= (
            SELECT id FROM notify_held WHERE channel = ? ORDER BY id DESC LIMIT 1 OFFSET ?)`, channel, channel, notifyHeldMax); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// takeHeld reads and deletes the messages held for channel, oldest first.
func (n *notifier) takeHeld(ctx context.Context, channel int64) ([]notifyMessage, error) {
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT message FROM notify_held WHERE channel = ? ORDER BY id", channel)
	if err != nil {
		return nil, err
	}
	var msgs []notifyMessage
	for rows.Next() {
		var raw []byte
		var msg notifyMessage
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, err
		}
		if json.Unmarshal(raw, &msg) == nil {
			msgs = append(msgs, msg)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM notify_held WHERE channel = ?", channel); err != nil {
		return nil, err
	}
	return msgs, tx.Commit()
}

// flushHeld sends, as one batch, what each channel without a digest held
// during quiet hours that have ended. Held messages of removed channels are
// deleted.
func (n *notifier) flushHeld(ctx context.Context, now time.Time) error {
	rows, err := n.db.QueryContext(ctx, "SELECT DISTINCT channel FROM notify_held")
	if err != nil {
		return err
	}
	var channels []int64
	for rows.Next() {
		var channel int64
		if err := rows.Scan(&channel); err != nil {
			rows.Close()
			return err
		}
		channels = append(channels, channel)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, channel := range channels {
		t := n.target(channel)
		if t != nil && (t.quietAt(now) || t.settings.Digest != nil) {
			continue
		}
		msgs, err := n.takeHeld(ctx, channel)
		if err != nil {
			return err
		}
		if t == nil || !t.enabled || len(msgs) == 0 {
			continue
		}
		if _, err := n.enqueue(ctx, newBatchMessage(msgs), []notifyQueued{{channel: channel, at: time.Now()}}); err != nil {
			return err
		}
		n.signal()
	}
	return nil
}

// claimBatch claims the other due deliveries of row's channel, to send with it as one message.
func (n *notifier) claimBatch(ctx context.Context, row *notifyDeliveryRow, now time.Time) []*notifyDeliveryRow {
	rows, err := n.db.QueryContext(ctx, `SELECT id, uuid, channel, message, attempts, cooldown_key, stamp FROM notify_deliveries
        WHERE status = 'pending' AND channel = ? AND next_at <= ? AND id != ? ORDER BY id LIMIT ?`,
		row.channel, now.UnixMilli(), row.id, notifyBatchMax-1)
	if err != nil {
		return nil
	}
	var found []*notifyDeliveryRow
	for rows.Next() {
		var r notifyDeliveryRow
		if rows.Scan(&r.id, &r.uuid, &r.channel, &r.message, &r.attempts, &r.key, &r.stamp) == nil {
			found = append(found, &r)
		}
	}
	rows.Close()
	claimed := found[:0]
	for _, r := range found {
		result, err := n.db.ExecContext(ctx, "UPDATE notify_deliveries SET status = 'sending', updated_at = ? WHERE id = ? AND status = 'pending'",
			now.UnixMilli(), r.id)
		if err != nil {
			break
		}
		if count, _ := result.RowsAffected(); count == 1 {
			claimed = append(claimed, r)
		}
	}
	return claimed
}
