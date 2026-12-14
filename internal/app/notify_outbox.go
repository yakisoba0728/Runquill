package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Notifications reach their channels through the notify_deliveries outbox:
// Notify writes one row per admitted channel, and the dispatcher sends due
// rows, at most one at a time per channel. A row survives a restart, so a
// manager that stops while a delivery waits for a retry sends it after it
// starts again. Each row carries the channel-independent message; the
// channel renders it with its current settings when it is sent.

const notifySchema = `
CREATE TABLE IF NOT EXISTS notify_channels (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    settings TEXT NOT NULL DEFAULT '{}',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS notify_secrets (
    channel INTEGER NOT NULL,
    name TEXT NOT NULL,
    value TEXT NOT NULL,
    PRIMARY KEY (channel, name)
);
CREATE TABLE IF NOT EXISTS notify_deliveries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    uuid TEXT NOT NULL,
    channel INTEGER NOT NULL,
    event TEXT NOT NULL,
    kind TEXT NOT NULL,
    severity TEXT NOT NULL,
    incident INTEGER,
    message TEXT NOT NULL,
    cooldown_key TEXT NOT NULL DEFAULT '',
    stamp INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL CHECK (status IN ('pending', 'sending', 'sent', 'failed', 'dropped')),
    attempts INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    response_code INTEGER,
    duration_ms INTEGER,
    error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS notify_deliveries_due ON notify_deliveries(next_at) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS notify_deliveries_channel ON notify_deliveries(channel, status);
CREATE INDEX IF NOT EXISTS notify_deliveries_key ON notify_deliveries(channel, cooldown_key);
CREATE INDEX IF NOT EXISTS notify_deliveries_created ON notify_deliveries(created_at);
CREATE INDEX IF NOT EXISTS notify_deliveries_incident ON notify_deliveries(incident) WHERE incident IS NOT NULL;
`

const (
	deliveryPending = "pending"
	deliverySending = "sending"
	deliverySent    = "sent"
	deliveryFailed  = "failed"
	deliveryDropped = "dropped"

	// notifyDeliveryRetention is how long delivery records are kept.
	notifyDeliveryRetention = 30 * 24 * time.Hour
	notifyPruneBatch        = 500
	// notifyStoreTimeout bounds the outbox and incident writes of one event.
	notifyStoreTimeout = 5 * time.Second
	// notifyCloseHorizon is how far ahead Close waits for retries; a delivery
	// due later, such as one a receiver asked to retry in a minute, is sent
	// after the next start.
	notifyCloseHorizon = 5 * time.Second
)

// newDeliveryID returns a random UUID, sent as X-Runquill-Delivery and kept across retries.
func newDeliveryID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// notifyQueued is one admitted channel for a message, with the cooldown stamp
// Notify recorded for it (zero for a recovery).
type notifyQueued struct {
	channel int64
	key     string
	stamp   time.Time
	// at is when the delivery falls due, for batching.
	at time.Time
	// batch marks at as the channel's batch time (batchAtLocked), which enqueue stores.
	batch bool
}

// notifyDropped is a pending delivery the outbox discarded.
type notifyDropped struct {
	channel int64
	key     string
	stamp   int64
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// enqueue writes the deliveries of one message in a transaction. A channel
// left with more than QueueSize pending deliveries loses the excess, the
// lowest severity first and the oldest first within a severity.
func (n *notifier) enqueue(ctx context.Context, msg notifyMessage, queued []notifyQueued) ([]notifyDropped, error) {
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var channels []int64
	for _, q := range queued {
		var stamp int64
		if !q.stamp.IsZero() {
			stamp = q.stamp.UnixNano()
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO notify_deliveries (uuid, channel, event, kind, severity, incident,
            message, cooldown_key, stamp, status, attempts, next_at, created_at, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?, ?, ?)`,
			newDeliveryID(), q.channel, string(msg.Event), msg.Kind, msg.Severity, nullID(msg.Incident), body,
			q.key, stamp, max(now, q.at.UnixMilli()), now, now); err != nil {
			return nil, err
		}
		if q.batch && q.channel != 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO notify_batches (channel, at) VALUES (?, ?)
                ON CONFLICT (channel) DO UPDATE SET at = max(at, excluded.at)`, q.channel, q.at.UnixMilli()); err != nil {
				return nil, err
			}
		}
		if !slices.Contains(channels, q.channel) {
			channels = append(channels, q.channel)
		}
	}
	var dropped []notifyDropped
	for _, channel := range channels {
		var pending int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM notify_deliveries WHERE channel = ? AND status = 'pending'",
			channel).Scan(&pending); err != nil {
			return nil, err
		}
		excess := pending - n.cfg.QueueSize
		if excess <= 0 {
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, cooldown_key, stamp FROM notify_deliveries
            WHERE channel = ? AND status = 'pending'
            ORDER BY CASE severity WHEN 'critical' THEN 2 WHEN 'warning' THEN 1 ELSE 0 END, id LIMIT ?`, channel, excess)
		if err != nil {
			return nil, err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			d := notifyDropped{channel: channel}
			if err := rows.Scan(&id, &d.key, &d.stamp); err != nil {
				rows.Close()
				return nil, err
			}
			ids, dropped = append(ids, id), append(dropped, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE notify_deliveries SET status = 'dropped', updated_at = ?,
                error = 'dropped: too many pending deliveries for this channel' WHERE id = ?`, now, id); err != nil {
				return nil, err
			}
		}
	}
	return dropped, tx.Commit()
}

// notifyDeliveryRow is a pending delivery the dispatcher claimed.
type notifyDeliveryRow struct {
	id       int64
	uuid     string
	channel  int64
	message  []byte
	attempts int
	key      string
	stamp    int64
}

// nextDue returns the oldest due pending delivery outside the busy channels, or nil.
func (n *notifier) nextDue(ctx context.Context, busy map[int64]bool, now time.Time) (*notifyDeliveryRow, error) {
	query := "SELECT id, uuid, channel, message, attempts, cooldown_key, stamp FROM notify_deliveries WHERE status = 'pending' AND next_at <= ?"
	args := []any{now.UnixMilli()}
	if len(busy) > 0 {
		query += " AND channel NOT IN (" + strings.TrimSuffix(strings.Repeat("?,", len(busy)), ",") + ")"
		for channel := range busy {
			args = append(args, channel)
		}
	}
	var row notifyDeliveryRow
	err := n.db.QueryRowContext(ctx, query+" ORDER BY next_at, id LIMIT 1", args...).
		Scan(&row.id, &row.uuid, &row.channel, &row.message, &row.attempts, &row.key, &row.stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &row, err
}

// nextWake is when the earliest pending delivery not yet due becomes due, or zero.
func (n *notifier) nextWake(ctx context.Context, now time.Time) (time.Time, error) {
	var at sql.NullInt64
	err := n.db.QueryRowContext(ctx, "SELECT min(next_at) FROM notify_deliveries WHERE status = 'pending' AND next_at > ?",
		now.UnixMilli()).Scan(&at)
	if err != nil || !at.Valid {
		return time.Time{}, err
	}
	return time.UnixMilli(at.Int64), nil
}

// hasPending reports whether a delivery is being sent or falls due before deadline.
func (n *notifier) hasPending(ctx context.Context, deadline time.Time) (bool, error) {
	var pending bool
	err := n.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM notify_deliveries
        WHERE status = 'sending' OR status = 'pending' AND next_at <= ?)`, deadline.UnixMilli()).Scan(&pending)
	return pending, err
}

func (n *notifier) signal() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// run is the dispatcher. After Close it keeps sending until no delivery falls
// due within notifyCloseHorizon, or until Close's context ends and cancels the
// notifier. Later retries stay in the outbox for the next start.
func (n *notifier) run() {
	defer close(n.done)
	finished := make(chan int64)
	busy := make(map[int64]bool)
	closing := n.closing
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		wait := n.dispatch(busy, finished)
		if closing == nil && len(busy) == 0 {
			pending, err := n.hasPending(context.Background(), time.Now().Add(notifyCloseHorizon))
			if err == nil && !pending {
				return
			}
		}
		timer.Reset(wait)
		select {
		case <-n.wake:
		case channel := <-finished:
			delete(busy, channel)
		case <-timer.C:
		case <-closing:
			closing = nil
		case <-n.ctx.Done():
			for len(busy) > 0 {
				delete(busy, <-finished)
			}
			return
		}
	}
}

// dispatch starts every due delivery whose channel is idle and returns how
// long to wait before looking again.
func (n *notifier) dispatch(busy map[int64]bool, finished chan<- int64) time.Duration {
	if n.ctx.Err() != nil {
		return time.Hour
	}
	ctx, cancel := context.WithTimeout(n.ctx, notifyStoreTimeout)
	defer cancel()
	now := time.Now()
	for {
		row, err := n.nextDue(ctx, busy, now)
		if err != nil {
			if n.ctx.Err() == nil {
				n.log.Warn("read pending notifications", "error", err)
			}
			return time.Second
		}
		if row == nil {
			break
		}
		target := n.target(row.channel)
		if target == nil || !target.enabled || target.channel == nil {
			n.settle(row, deliveryDropped, 0, notifySendResult{err: errors.New("dropped: the channel was removed, disabled or lacks its secrets")})
			continue
		}
		result, err := n.db.ExecContext(ctx, "UPDATE notify_deliveries SET status = 'sending', updated_at = ? WHERE id = ? AND status = 'pending'",
			now.UnixMilli(), row.id)
		if err != nil {
			return time.Second
		}
		if claimed, _ := result.RowsAffected(); claimed != 1 {
			continue
		}
		busy[row.channel] = true
		group := []*notifyDeliveryRow{row}
		if row.channel != 0 && n.cfg.BatchWindow > 0 {
			group = append(group, n.claimBatch(ctx, row, now)...)
		}
		go func() {
			defer func() { finished <- row.channel }()
			n.attempt(group, target)
		}()
	}
	next, err := n.nextWake(ctx, now)
	if err != nil {
		return time.Second
	}
	if next.IsZero() {
		return time.Minute
	}
	return max(time.Until(next), time.Millisecond)
}

// attempt sends claimed deliveries of one channel, as one message, and records the outcome.
func (n *notifier) attempt(group []*notifyDeliveryRow, target *notifyTarget) {
	var rows []*notifyDeliveryRow
	var msgs []notifyMessage
	attempts := 0
	for _, row := range group {
		var msg notifyMessage
		if err := json.Unmarshal(row.message, &msg); err != nil {
			n.settle(row, deliveryFailed, row.attempts, notifySendResult{err: errors.New("unreadable message")})
			continue
		}
		msg.Delivery = row.uuid
		rows, msgs = append(rows, row), append(msgs, msg)
		attempts = max(attempts, row.attempts)
	}
	if len(rows) == 0 {
		return
	}
	msg := msgs[0]
	if len(msgs) > 1 {
		msg = newBatchMessage(msgs)
	}
	result := n.send(n.ctx, target, msg)
	if result.err != nil && n.ctx.Err() != nil {
		// Shutdown interrupted the attempt: send it again after the restart.
		for _, row := range rows {
			n.settle(row, deliveryPending, row.attempts, notifySendResult{})
		}
		return
	}
	attempts++
	status := deliverySent
	switch {
	case result.err == nil:
	case result.retry && attempts < n.cfg.Attempts:
		status = deliveryPending
		result.after = max(result.after, n.cfg.Backoff<<(attempts-1))
		n.log.Debug("notification attempt failed", "kind", string(msg.Event), "channel", target.label(),
			"attempt", attempts, "error", result.err)
	default:
		status = deliveryFailed
	}
	for _, row := range rows {
		n.settle(row, status, attempts, result)
	}
}

// settle writes the outcome of a delivery and updates the channel's counters.
func (n *notifier) settle(row *notifyDeliveryRow, status string, attempts int, result notifySendResult) {
	ctx, cancel := context.WithTimeout(context.Background(), notifyStoreTimeout)
	defer cancel()
	now := time.Now()
	var code, duration any
	if result.code != 0 {
		code = result.code
	}
	if result.duration > 0 {
		duration = result.duration.Milliseconds()
	}
	message := ""
	if result.err != nil {
		message = notifyTruncate(result.err.Error(), 500)
	}
	if _, err := n.db.ExecContext(ctx, `UPDATE notify_deliveries SET status = ?, attempts = ?, next_at = ?, updated_at = ?,
        response_code = coalesce(?, response_code), duration_ms = coalesce(?, duration_ms), error = ? WHERE id = ?`,
		status, attempts, now.Add(result.after).UnixMilli(), now.UnixMilli(), code, duration, message, row.id); err != nil {
		n.log.Warn("record notification delivery", "error", err)
	}
	if status == deliveryPending {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	counts := n.countsLocked(row.channel)
	switch status {
	case deliverySent:
		counts.sent.Add(1)
	case deliveryFailed:
		counts.failed.Add(1)
		n.forgetLocked(row.channel, row.key, row.stamp)
		n.log.Warn("notification not delivered", "kind", eventOf(row.message), "channel", channelLabel(row.channel), "error", result.err)
	case deliveryDropped:
		counts.dropped.Add(1)
		n.forgetLocked(row.channel, row.key, row.stamp)
	}
}

func eventOf(message []byte) string {
	var msg struct {
		Event string `json:"event"`
	}
	json.Unmarshal(message, &msg)
	return msg.Event
}

// channelLabel names a channel in logs and metrics: "env" for RUNQUILL_NOTIFY_URL, otherwise its ID.
func channelLabel(id int64) string {
	if id == 0 {
		return notifyKindEnv
	}
	return strconv.FormatInt(id, 10)
}

// notifySendResult is the outcome of one request.
type notifySendResult struct {
	code     int
	duration time.Duration
	retry    bool
	after    time.Duration
	err      error
}

// send renders msg for target and posts it once. Errors never contain the
// channel's secrets.
func (n *notifier) send(ctx context.Context, target *notifyTarget, msg notifyMessage) notifySendResult {
	label := target.errorLabel()
	req, err := target.channel.Render(msg, target.settings.Locale)
	if err != nil {
		return notifySendResult{err: errors.New(label + ": " + notifyScrub(err.Error(), target.secrets))}
	}
	attemptCtx, cancel := context.WithTimeout(ctx, n.cfg.Timeout)
	defer cancel()
	start := time.Now()
	res, err := n.client.Do(req.WithContext(attemptCtx))
	result := notifySendResult{duration: time.Since(start)}
	if err != nil {
		for _, refused := range []error{errNotifyRedirect, errNotifyMethodRedirect} {
			if errors.Is(err, refused) {
				result.err = errors.New(label + ": " + refused.Error())
				return result
			}
		}
		result.retry = ctx.Err() == nil
		result.err = notifyRedact(err, label, target.secrets)
		return result
	}
	defer res.Body.Close()
	result.code = res.StatusCode
	result.retry, result.after, err = target.channel.Classify(res)
	io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
	if err != nil {
		result.err = errors.New(label + ": " + notifyScrub(err.Error(), target.secrets))
	}
	return result
}

// notifyRedact drops the *url.Error wrapper, which embeds the URL, and scrubs
// any remaining secret.
func notifyRedact(err error, label string, secrets []string) error {
	msg := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) {
		msg = ue.Err.Error()
		if ue.Timeout() {
			msg = "request timed out"
		}
	}
	return errors.New(label + ": " + notifyScrub(msg, secrets))
}

// notifyScrub replaces each secret in text, and the path and query of a
// secret URL, which services such as Slack use as the credential.
func notifyScrub(text string, secrets []string) string {
	for _, secret := range secrets {
		if len(secret) < 4 {
			continue
		}
		text = strings.ReplaceAll(text, secret, "[redacted]")
		if u, err := url.Parse(secret); err == nil && u.Host != "" {
			if u.RawQuery != "" {
				text = strings.ReplaceAll(text, u.RawQuery, "[redacted]")
			}
			if len(u.Path) > 1 {
				text = strings.ReplaceAll(text, u.Path, "[redacted]")
			}
		}
	}
	return text
}

// resumeSending returns deliveries a stopped manager was sending to the queue.
// The receiver may then see one twice; X-Runquill-Delivery identifies repeats.
func (n *notifier) resumeSending(ctx context.Context) error {
	_, err := n.db.ExecContext(ctx, "UPDATE notify_deliveries SET status = 'pending' WHERE status = 'sending'")
	return err
}

// seedCooldowns restores the cooldown stamps of problems notified before a
// restart whose incident is still open, so the problem is not repeated at
// once and its recovery is still sent.
func (n *notifier) seedCooldowns(ctx context.Context) error {
	rows, err := n.db.QueryContext(ctx, `SELECT d.channel, d.cooldown_key, d.stamp FROM notify_deliveries d
        JOIN incidents i ON i.id = d.incident AND i.resolved_at IS NULL
        WHERE d.stamp > 0 AND d.status IN ('pending', 'sending', 'sent')
        AND d.id = (SELECT max(e.id) FROM notify_deliveries e
            WHERE e.channel = d.channel AND e.cooldown_key = d.cooldown_key AND e.status IN ('pending', 'sending', 'sent'))`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var channel, stamp int64
		var key string
		if err := rows.Scan(&channel, &key, &stamp); err != nil {
			return err
		}
		sent := n.lastSent[channel]
		if sent == nil {
			sent = make(map[string]time.Time)
			n.lastSent[channel] = sent
		}
		sent[key] = time.Unix(0, stamp)
	}
	return rows.Err()
}

// pruneDeliveries deletes finished delivery records older than the retention.
func (n *notifier) pruneDeliveries(ctx context.Context, now time.Time) (int64, error) {
	cutoff := now.Add(-notifyDeliveryRetention).UnixMilli()
	var pruned int64
	for {
		result, err := n.db.ExecContext(ctx, `DELETE FROM notify_deliveries WHERE id IN (
            SELECT id FROM notify_deliveries WHERE created_at < ? AND status NOT IN ('pending', 'sending') ORDER BY id LIMIT ?)`,
			cutoff, notifyPruneBatch)
		if err != nil {
			return pruned, err
		}
		count, err := result.RowsAffected()
		pruned += count
		if err != nil || count < notifyPruneBatch {
			return pruned, err
		}
	}
}

// recordTest stores a panel test send in the delivery history.
func (n *notifier) recordTest(ctx context.Context, channel int64, msg notifyMessage, result notifySendResult) {
	body, _ := json.Marshal(msg)
	status, message := deliverySent, ""
	if result.err != nil {
		status, message = deliveryFailed, notifyTruncate(result.err.Error(), 500)
	}
	var code any
	if result.code != 0 {
		code = result.code
	}
	now := time.Now().UnixMilli()
	if _, err := n.db.ExecContext(ctx, `INSERT INTO notify_deliveries (uuid, channel, event, kind, severity, message, status,
        attempts, next_at, created_at, updated_at, response_code, duration_ms, error) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)`,
		msg.Delivery, channel, string(msg.Event), msg.Kind, msg.Severity, body, status, now, now, now, code,
		result.duration.Milliseconds(), message); err != nil {
		n.log.Warn("record notification test", "error", err)
	}
}

// notifyDeliveryView is one delivery record in GET /api/notify/deliveries.
type notifyDeliveryView struct {
	ID             int64      `json:"id"`
	Delivery       string     `json:"delivery"`
	Channel        int64      `json:"channel"`
	Event          string     `json:"event"`
	Kind           string     `json:"kind"`
	Severity       string     `json:"severity"`
	Incident       int64      `json:"incident,omitempty"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	ResponseCode   int        `json:"response_code,omitempty"`
	DurationMillis int64      `json:"duration_ms,omitempty"`
	Error          string     `json:"error,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	NextAttemptAt  *time.Time `json:"next_attempt_at,omitempty"`
}

type notifyDeliveryPage struct {
	Deliveries []notifyDeliveryView `json:"deliveries"`
	// Next is the cursor for the following (older) page, or zero on the last page.
	Next int64 `json:"next,omitempty"`
}

type notifyDeliveryFilter struct {
	channel int64 // -1 for every channel
	// incident is 0 for every delivery, otherwise only those of that incident.
	incident int64
	// statuses is empty for every status.
	statuses      []string
	before, limit int64
}

func readNotifyDeliveries(ctx context.Context, db *sql.DB, filter notifyDeliveryFilter) (notifyDeliveryPage, error) {
	page := notifyDeliveryPage{Deliveries: []notifyDeliveryView{}}
	where, args := "id < ?", []any{filter.before}
	if filter.channel >= 0 {
		where, args = where+" AND channel = ?", append(args, filter.channel)
	}
	if filter.incident > 0 {
		where, args = where+" AND incident = ?", append(args, filter.incident)
	}
	if len(filter.statuses) > 0 {
		where += " AND status IN (" + strings.TrimSuffix(strings.Repeat("?,", len(filter.statuses)), ",") + ")"
		for _, status := range filter.statuses {
			args = append(args, status)
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT id, uuid, channel, event, kind, severity, coalesce(incident, 0), status, attempts,
        coalesce(response_code, 0), coalesce(duration_ms, 0), error, created_at, updated_at, next_at
        FROM notify_deliveries WHERE `+where+` ORDER BY id DESC LIMIT ?`, append(args, filter.limit+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var d notifyDeliveryView
		var created, updated, next int64
		if err := rows.Scan(&d.ID, &d.Delivery, &d.Channel, &d.Event, &d.Kind, &d.Severity, &d.Incident, &d.Status, &d.Attempts,
			&d.ResponseCode, &d.DurationMillis, &d.Error, &created, &updated, &next); err != nil {
			return page, err
		}
		d.CreatedAt, d.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
		if d.Status == deliveryPending {
			at := time.UnixMilli(next).UTC()
			d.NextAttemptAt = &at
		}
		page.Deliveries = append(page.Deliveries, d)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if int64(len(page.Deliveries)) > filter.limit {
		page.Deliveries = page.Deliveries[:filter.limit]
		page.Next = page.Deliveries[len(page.Deliveries)-1].ID
	}
	return page, nil
}

// notifyHTTPClient copies base and refuses redirects that would lose the event.
func notifyHTTPClient(base *http.Client) *http.Client {
	client := &http.Client{}
	if base != nil {
		*client = *base
	}
	client.CheckRedirect = notifyCheckRedirect
	return client
}
