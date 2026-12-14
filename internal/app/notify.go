package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Outbound notifications for operator-relevant fleet events.
//
// Webhook URLs and tokens are treated as secrets (Slack and similar services
// embed a token in the URL): they are never logged and never included in
// returned errors. The channels are in notify_channels.go, the outbox in
// notify_outbox.go and incidents in incidents.go.

const (
	notifyFormatSlack = "slack" // {"text": ...} plus structured fields (default)
	notifyFormatText  = "text"  // {"text": ...} only, for strict receivers

	notifyDefaultCooldown   = 30 * time.Minute
	notifyDefaultStallAfter = 10 * time.Minute
	notifyDefaultTimeout    = 10 * time.Second
	notifyDefaultAttempts   = 3
	notifyDefaultBackoff    = time.Second
	notifyDefaultQueueSize  = 500
	notifyMaxTracked        = 4096
	notifyUserAgent         = "runquill"
)

type notifyKind string

const (
	notifyQueueStalled      notifyKind = "queue_stalled"
	notifyQueueRecovered    notifyKind = "queue_recovered"
	notifyHostOffline       notifyKind = "host_offline"
	notifyHostRecovered     notifyKind = "host_recovered"
	notifyJobFailed         notifyKind = "job_failed"
	notifyBackupFailed      notifyKind = "backup_failed"
	notifyBackupRecovered   notifyKind = "backup_recovered"
	notifyGitHubUnreachable notifyKind = "github_unreachable"
	notifyGitHubRecovered   notifyKind = "github_recovered"

	notifyLaunchFailing       notifyKind = "launch_failing"
	notifyLaunchRecovered     notifyKind = "launch_recovered"
	notifyJobOOM              notifyKind = "job_oom"
	notifyImagePullFailed     notifyKind = "image_pull_failed"
	notifyImagePullRecovered  notifyKind = "image_pull_recovered"
	notifyCapacitySaturated   notifyKind = "capacity_saturated"
	notifyCapacityRecovered   notifyKind = "capacity_recovered"
	notifyWarmTargetUnmet     notifyKind = "warm_target_unmet"
	notifyWarmTargetMet       notifyKind = "warm_target_met"
	notifyGitHubRateLow       notifyKind = "github_rate_low"
	notifyGitHubRateRecovered notifyKind = "github_rate_recovered"
	notifyAuthFailures        notifyKind = "auth_failures"
	notifyBackupStale         notifyKind = "backup_stale"
	notifyBackupFresh         notifyKind = "backup_fresh"
	notifyCostBudget          notifyKind = "cost_budget"
	notifyJobConclusion       notifyKind = "job_conclusion"
	notifyAudit               notifyKind = "audit"
	notifyManagerStarted      notifyKind = "manager_started"
	notifyRuleTriggered       notifyKind = "rule_triggered"
	notifyRuleRecovered       notifyKind = "rule_recovered"
)

// notifyEvent is one notification. Only the fields relevant to Kind need to be set.
type notifyEvent struct {
	Kind       notifyKind
	Host       string        // host_offline, host_recovered, launch_failing, image_pull_failed, warm_target_unmet
	Pool       string        // launch_failing, job_oom, warm_target_unmet
	Repository string        // job_failed, job_oom, job_conclusion
	Job        string        // job_failed, job_oom, job_conclusion: job name
	JobID      int64         // job_failed, job_oom, job_conclusion: GitHub job id
	Reason     string        // job_failed, backup_failed, github_unreachable, launch_failing, image_pull_failed: short reason
	Waiting    time.Duration // queue_stalled: age of the oldest queued job; github_unreachable: failing for; backup_stale: since the last success
	Threshold  time.Duration // queue_stalled: configured stall threshold; backup_stale: the age that alerts
	// Subject names what the event is about: the image, the authentication surface, the audit action,
	// the manager version or the budget period (daily or monthly).
	Subject string
	// Detail adds to Subject: the client address, the audit target, the budget's day or month, or a job's conclusion.
	Detail string
	Actor  string  // audit: the member's login
	Unit   string  // cost_budget: the currency
	Value  float64 // capacity_saturated, github_rate_low: share; warm_target_unmet: idle warm runners; cost_budget: cost
	Limit  float64 // the threshold Value crossed: a share, the warm target or the budget
	Count  int     // launch_failing: consecutive failures; capacity_saturated: queued jobs
	// Rule and Title name the user rule of a rule event; Severity replaces the kind's default severity.
	// A rule event's Subject is the series, Detail its scope and Reason the condition, such as "p95 > 600".
	Rule     int64
	Title    string
	Severity string
	Time     time.Time
	// forget resolves the incident a recovery names without a message, for a subject that is gone.
	forget bool
}

// key identifies the condition an event reports, for dedupe and cooldown.
// Recovery events share the key of the problem they resolve.
func (e notifyEvent) key() string {
	switch e.Kind {
	case notifyQueueStalled, notifyQueueRecovered:
		return "queue"
	case notifyHostOffline, notifyHostRecovered:
		return "host/" + e.Host
	case notifyJobFailed:
		return "job/" + e.Repository + "/" + strconv.FormatInt(e.JobID, 10) + "/" + e.Job
	case notifyBackupFailed, notifyBackupRecovered:
		return "backup"
	case notifyGitHubUnreachable, notifyGitHubRecovered:
		return "github"
	case notifyLaunchFailing, notifyLaunchRecovered:
		return "launch/" + launchScope(e.Host, e.Pool)
	case notifyJobOOM:
		return "oom/" + strconv.FormatInt(e.JobID, 10)
	case notifyImagePullFailed, notifyImagePullRecovered:
		return "image/" + e.Host + " " + e.Subject
	case notifyCapacitySaturated, notifyCapacityRecovered:
		return "capacity"
	case notifyWarmTargetUnmet, notifyWarmTargetMet:
		return "warm/" + e.Host
	case notifyGitHubRateLow, notifyGitHubRateRecovered:
		return "github_rate"
	case notifyAuthFailures:
		return "auth/" + e.Subject + " " + e.Detail
	case notifyBackupStale, notifyBackupFresh:
		return "backup_stale"
	case notifyCostBudget:
		return "cost/" + e.Subject + "/" + e.Detail
	case notifyJobConclusion:
		return "conclusion/" + strconv.FormatInt(e.JobID, 10)
	case notifyRuleTriggered, notifyRuleRecovered:
		return "rule/" + strconv.FormatInt(e.Rule, 10)
	case notifyAudit, notifyManagerStarted:
		// Every one is its own notification.
		return string(e.Kind) + "/" + e.Subject + " " + e.Detail + "/" + strconv.FormatInt(e.Time.UnixNano(), 10)
	}
	return string(e.Kind)
}

func (e notifyEvent) recovery() bool {
	switch e.Kind {
	case notifyQueueRecovered, notifyHostRecovered, notifyBackupRecovered, notifyGitHubRecovered,
		notifyLaunchRecovered, notifyImagePullRecovered, notifyCapacityRecovered, notifyWarmTargetMet,
		notifyGitHubRateRecovered, notifyBackupFresh, notifyRuleRecovered:
		return true
	}
	return false
}

// launchScope is the scope of launch_failing: the host, or the pool when no single host is to blame.
func launchScope(host, pool string) string {
	if host != "" {
		return "host:" + host
	}
	return "pool:" + cmp.Or(pool, defaultWorkerPool)
}

// percent writes a share such as 0.0731 as "7.3%".
func percent(share float64) string {
	return strconv.FormatFloat(math.Round(share*1000)/10, 'f', -1, 64) + "%"
}

func (e notifyEvent) text() string {
	var s string
	switch e.Kind {
	case notifyQueueStalled:
		s = fmt.Sprintf("Runquill: queue stalled, oldest queued job has waited %s (threshold %s)",
			e.Waiting.Round(time.Second), e.Threshold.Round(time.Second))
	case notifyQueueRecovered:
		s = "Runquill: queue recovered, queued jobs are starting again"
	case notifyHostOffline:
		s = fmt.Sprintf("Runquill: Docker host %q is offline", e.Host)
	case notifyHostRecovered:
		s = fmt.Sprintf("Runquill: Docker host %q is back online", e.Host)
	case notifyJobFailed:
		s = fmt.Sprintf("Runquill: job %q (%d) in %s failed", e.Job, e.JobID, e.Repository)
		if e.Reason != "" {
			s += ": " + e.Reason
		}
	case notifyBackupFailed:
		s = "Runquill: scheduled backup failed: " + e.Reason
	case notifyBackupRecovered:
		s = "Runquill: scheduled backups are succeeding again"
	case notifyGitHubUnreachable:
		s = fmt.Sprintf("Runquill: GitHub API unavailable for %s: %s", e.Waiting.Round(time.Second), e.Reason)
	case notifyGitHubRecovered:
		s = "Runquill: GitHub API access recovered"
	case notifyLaunchFailing:
		s = fmt.Sprintf("Runquill: %d runner launches in a row failed on %s", e.Count, notifyScopeLabel(launchScope(e.Host, e.Pool), false))
		if e.Reason != "" {
			s += ": " + e.Reason
		}
	case notifyLaunchRecovered:
		s = "Runquill: runners launch again on " + notifyScopeLabel(launchScope(e.Host, e.Pool), false)
	case notifyJobOOM:
		s = fmt.Sprintf("Runquill: job %q (%d) in %s ran out of memory in pool %s", e.Job, e.JobID, e.Repository, cmp.Or(e.Pool, defaultWorkerPool))
	case notifyImagePullFailed:
		s = fmt.Sprintf("Runquill: could not pull runner image %s on %q: %s", e.Subject, e.Host, e.Reason)
	case notifyImagePullRecovered:
		s = fmt.Sprintf("Runquill: runner image %s is ready on %q", e.Subject, e.Host)
	case notifyCapacitySaturated:
		s = fmt.Sprintf("Runquill: %s of runner slots in use with %d jobs waiting, for %s", percent(e.Value), e.Count, e.Waiting.Round(time.Second))
	case notifyCapacityRecovered:
		s = "Runquill: runner slots are free again"
	case notifyWarmTargetUnmet:
		s = fmt.Sprintf("Runquill: Docker host %q keeps %d of %d warm runners", e.Host, int(e.Value), int(e.Limit))
	case notifyWarmTargetMet:
		s = fmt.Sprintf("Runquill: Docker host %q keeps its warm runners again", e.Host)
	case notifyGitHubRateLow:
		s = fmt.Sprintf("Runquill: %s of the GitHub API rate limit left", percent(e.Value))
	case notifyGitHubRateRecovered:
		s = "Runquill: the GitHub API rate limit has room again"
	case notifyAuthFailures:
		s = fmt.Sprintf("Runquill: refusing %s for repeated %s authentication failures", e.Detail, e.Subject)
	case notifyBackupStale:
		s = fmt.Sprintf("Runquill: the last scheduled backup succeeded %s ago", e.Waiting.Round(time.Second))
	case notifyBackupFresh:
		s = "Runquill: scheduled backups are current again"
	case notifyCostBudget:
		s = fmt.Sprintf("Runquill: %s cost %s %s is over the budget of %s %s", e.Subject,
			formatMoney(e.Value, e.Unit), e.Unit, formatMoney(e.Limit, e.Unit), e.Unit)
	case notifyJobConclusion:
		s = fmt.Sprintf("Runquill: job %q (%d) in %s concluded %s", e.Job, e.JobID, e.Repository, e.Detail)
	case notifyAudit:
		s = fmt.Sprintf("Runquill: %s by %s: %s", e.Subject, cmp.Or(e.Actor, "runquill"), e.Detail)
	case notifyManagerStarted:
		s = "Runquill: manager started, version " + e.Subject
	case notifyRuleTriggered:
		s = fmt.Sprintf("Runquill: rule %q: %s%s is %s, against %s for %s", e.Title, e.Subject, ruleScopeSuffix(e.Detail, false),
			alertNumber(e.Value), e.Reason, e.Waiting.Round(time.Second))
	case notifyRuleRecovered:
		s = fmt.Sprintf("Runquill: rule %q: %s%s is back within its threshold", e.Title, e.Subject, ruleScopeSuffix(e.Detail, false))
	default:
		s = "Runquill: " + string(e.Kind)
	}
	// Slack mrkdwn control characters.
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// notifyPayload is the RUNQUILL_NOTIFY_URL body. The fields after Timestamp
// came with the events added after it; the earlier events never set them.
type notifyPayload struct {
	Text       string   `json:"text"`
	Source     string   `json:"source,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Host       string   `json:"host,omitempty"`
	Repository string   `json:"repository,omitempty"`
	Job        string   `json:"job,omitempty"`
	JobID      int64    `json:"job_id,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	WaitingSec int64    `json:"waiting_seconds,omitempty"`
	Timestamp  string   `json:"timestamp,omitempty"`
	Pool       string   `json:"pool,omitempty"`
	Subject    string   `json:"subject,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	Actor      string   `json:"actor,omitempty"`
	Unit       string   `json:"unit,omitempty"`
	Value      *float64 `json:"value,omitempty"`
	Limit      *float64 `json:"limit,omitempty"`
	Count      int      `json:"count,omitempty"`
}

func (e notifyEvent) payload(format string) notifyPayload {
	if format == notifyFormatText {
		return notifyPayload{Text: e.text()}
	}
	p := notifyPayload{
		Text: e.text(), Source: "runquill", Kind: string(e.Kind), Host: e.Host,
		Repository: e.Repository, Job: e.Job, JobID: e.JobID, Reason: e.Reason,
		WaitingSec: int64(e.Waiting / time.Second), Timestamp: e.Time.UTC().Format(time.RFC3339),
		Pool: e.Pool, Subject: e.Subject, Detail: e.Detail, Actor: e.Actor, Unit: e.Unit, Count: e.Count,
	}
	if e.measured() {
		p.Value, p.Limit = &e.Value, &e.Limit
	}
	return p
}

// measured reports whether the event carries Value and Limit, which may be 0.
func (e notifyEvent) measured() bool {
	switch e.Kind {
	case notifyCapacitySaturated, notifyWarmTargetUnmet, notifyGitHubRateLow, notifyCostBudget, notifyRuleTriggered:
		return true
	}
	return false
}

// notifyConfig configures a notifier. Zero values select defaults.
type notifyConfig struct {
	URL        string        // RUNQUILL_NOTIFY_URL: https, or http to a loopback host; empty for none
	Format     string        // notifyFormatSlack (default) or notifyFormatText
	Cooldown   time.Duration // minimum gap between repeats of one condition on one channel
	StallAfter time.Duration // queue stall threshold, for the caller's deriveNotifyEvents input
	Timeout    time.Duration // per request
	Attempts   int           // total attempts per delivery
	Backoff    time.Duration // first retry delay, doubled per attempt
	QueueSize  int           // pending deliveries kept per channel
	Client     *http.Client  // optional; copied and given a redirect policy
	Logger     *slog.Logger  // optional; defaults to slog.Default()
	// DB holds the outbox, incidents and panel channels; nil uses a private
	// in-memory database that ends with the notifier.
	DB *sql.DB
	// PanelURL is the RUNQUILL_PANEL_URL origin incident links start with; empty for none.
	PanelURL string
	// TelegramAPI replaces https://api.telegram.org, for tests.
	TelegramAPI string
	// MaintainEvery spaces incident and delivery housekeeping.
	MaintainEvery time.Duration
	// BatchWindow is the gap between two messages on one panel channel; negative sends every event at once.
	BatchWindow time.Duration

	now func() time.Time // test clock for incidents and cooldowns
}

// notifierFromEnv builds a notifier from RUNQUILL_NOTIFY_* variables.
// It returns (nil, nil) when RUNQUILL_NOTIFY_URL is unset; a nil *notifier is
// safe to use and does nothing.
func notifierFromEnv(getenv func(string) string) (*notifier, error) {
	cfg, ok, err := notifyConfigFromEnv(getenv)
	if err != nil || !ok {
		return nil, err
	}
	return newNotifier(cfg)
}

// notifyConfigFromEnv reads RUNQUILL_NOTIFY_*. ok reports whether
// RUNQUILL_NOTIFY_URL is set; the cooldown and stall threshold apply to the
// panel's channels as well, so they are read and checked either way.
func notifyConfigFromEnv(getenv func(string) string) (notifyConfig, bool, error) {
	cfg := notifyConfig{URL: strings.TrimSpace(getenv("RUNQUILL_NOTIFY_URL")),
		Format: strings.TrimSpace(getenv("RUNQUILL_NOTIFY_FORMAT"))}
	for _, d := range []struct {
		name string
		dst  *time.Duration
	}{{"RUNQUILL_NOTIFY_COOLDOWN", &cfg.Cooldown}, {"RUNQUILL_NOTIFY_STALL_AFTER", &cfg.StallAfter}} {
		raw := strings.TrimSpace(getenv(d.name))
		if raw == "" {
			continue
		}
		v, err := time.ParseDuration(raw)
		if err != nil || v <= 0 {
			return notifyConfig{}, false, fmt.Errorf("%s must be a positive duration such as 30m", d.name)
		}
		*d.dst = v
	}
	if err := cfg.normalize(); err != nil {
		return notifyConfig{}, false, err
	}
	return cfg, cfg.URL != "", nil
}

// normalize checks the configuration and fills in defaults. Its errors never mention the URL.
func (cfg *notifyConfig) normalize() error {
	if cfg.URL != "" {
		if err := notifyValidateURL(cfg.URL); err != nil {
			return err
		}
	}
	switch cfg.Format {
	case "":
		cfg.Format = notifyFormatSlack
	case notifyFormatSlack, notifyFormatText:
	default:
		return fmt.Errorf("notify format must be %q or %q", notifyFormatSlack, notifyFormatText)
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = notifyDefaultCooldown
	}
	if cfg.StallAfter <= 0 {
		cfg.StallAfter = notifyDefaultStallAfter
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = notifyDefaultTimeout
	}
	if cfg.Attempts <= 0 {
		cfg.Attempts = notifyDefaultAttempts
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = notifyDefaultBackoff
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = notifyDefaultQueueSize
	}
	if cfg.MaintainEvery <= 0 {
		cfg.MaintainEvery = time.Minute
	}
	if cfg.BatchWindow == 0 {
		cfg.BatchWindow = notifyBatchWindow
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	return nil
}

var (
	errNotifyRedirect       = errors.New("webhook redirect to a different host refused")
	errNotifyMethodRedirect = errors.New("webhook redirect refused because it would resend the POST as a GET without its body; only 307 and 308 redirects are followed")
)

// notifier is the notification bus. Notify records the incident an event
// opens or resolves, decides which channels receive it (admit), and writes
// the deliveries to the outbox; the dispatcher (run) sends them.
type notifier struct {
	cfg       notifyConfig
	client    *http.Client
	log       *slog.Logger
	db        *sql.DB
	ownDB     bool
	incidents *incidentTracker
	// rules are the alert rules in force.
	rules atomic.Pointer[alertRuleSet]
	// silences are the silences in force.
	silences atomic.Pointer[[]alertSilence]

	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{} // the dispatcher has stopped
	maintDone chan struct{}
	closing   chan struct{} // closed by Close
	wake      chan struct{}
	finish    sync.Once

	mu       sync.Mutex
	closed   bool
	env      *notifyTarget           // RUNQUILL_NOTIFY_URL, nil when unset
	targets  map[int64]*notifyTarget // panel channels by ID
	lastSent map[int64]map[string]time.Time
	counts   map[int64]*notifyCounts
	// batches is when each panel channel's latest batch goes out.
	batches map[int64]time.Time
}

type notifyCounts struct {
	sent, failed, dropped atomic.Uint64
}

// notifyTarget is one channel as the bus routes to it: RUNQUILL_NOTIFY_URL
// (ID 0) or a channel configured in the panel.
type notifyTarget struct {
	id       int64
	name     string
	kind     string
	enabled  bool
	settings notifyChannelSettings
	// quiet is the schedule of the channel's quiet hours, nil without them.
	quiet *warmSchedule
	// channel is nil while a required secret is missing.
	channel notifyChannel
	missing []string
	// secrets are scrubbed from every error the channel reports.
	secrets     []string
	secretState map[string]notifySecretState
	headerNames []string
	created     time.Time
	updated     time.Time
}

func (t *notifyTarget) label() string { return channelLabel(t.id) }

func (t *notifyTarget) errorLabel() string {
	if t.kind == notifyKindEnv {
		return "notify webhook"
	}
	return "notify " + t.kind
}

func newNotifier(cfg notifyConfig) (*notifier, error) {
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	if cfg.URL == "" && cfg.DB == nil {
		return nil, errors.New("notify URL is not a valid absolute URL")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &notifier{cfg: cfg, client: notifyHTTPClient(cfg.Client), log: logger, db: cfg.DB, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), maintDone: make(chan struct{}), closing: make(chan struct{}), wake: make(chan struct{}, 1),
		targets: make(map[int64]*notifyTarget), lastSent: make(map[int64]map[string]time.Time),
		counts: make(map[int64]*notifyCounts)}
	start, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	if n.db == nil {
		db, err := sql.Open("sqlite", "file::memory:?_pragma=busy_timeout(5000)")
		if err != nil {
			cancel()
			return nil, err
		}
		db.SetMaxOpenConns(1)
		db.SetConnMaxLifetime(0)
		db.SetConnMaxIdleTime(0)
		n.db, n.ownDB = db, true
	}
	fail := func(err error) (*notifier, error) {
		cancel()
		if n.ownDB {
			n.db.Close()
		}
		return nil, err
	}
	if _, err := n.db.ExecContext(start, notifySchema+incidentSchema+alertSchema+alertSilenceSchema+notifyHeldSchema+notifyDigestSchema+notifyBatchSchema); err != nil {
		return fail(fmt.Errorf("create notification tables: %w", err))
	}
	if cfg.URL != "" {
		n.env = envNotifyTarget(cfg)
	}
	n.cfg.URL, n.cfg.Client = "", nil
	doc, revision, err := loadAlertDocument(start, n.db)
	if err != nil {
		return fail(fmt.Errorf("read alert rules: %w", err))
	}
	n.rules.Store(doc.ruleSet(n.cfg, revision))
	silences, err := loadSilences(start, n.db, n.cfg.now())
	if err != nil {
		return fail(fmt.Errorf("read silences: %w", err))
	}
	n.silences.Store(&silences)
	targets, err := loadNotifyTargets(start, n.db, n.cfg, n.log)
	if err != nil {
		return fail(fmt.Errorf("load notification channels: %w", err))
	}
	n.targets = targets
	if n.batches, err = loadNotifyBatches(start, n.db); err != nil {
		return fail(fmt.Errorf("read notification batches: %w", err))
	}
	if err := n.resumeSending(start); err != nil {
		return fail(fmt.Errorf("resume notification deliveries: %w", err))
	}
	if err := n.seedCooldowns(start); err != nil {
		return fail(fmt.Errorf("read notification cooldowns: %w", err))
	}
	n.incidents = newIncidentTracker(n.db, n.log)
	if err := n.incidents.refresh(start); err != nil {
		return fail(fmt.Errorf("read incidents: %w", err))
	}
	go n.run()
	go n.maintain()
	return n, nil
}

// envNotifyTarget is the read-only channel RUNQUILL_NOTIFY_URL configures.
func envNotifyTarget(cfg notifyConfig) *notifyTarget {
	return &notifyTarget{id: 0, name: "RUNQUILL_NOTIFY_URL", kind: notifyKindEnv, enabled: true,
		settings: notifyChannelSettings{Locale: notifyLocaleEnglish, Detail: notifyDetailFull, MinSeverity: severityInfo,
			Kinds: []string{}, Format: cfg.Format},
		channel: &envChannel{url: cfg.URL, format: cfg.Format}, secrets: []string{cfg.URL},
		secretState: map[string]notifySecretState{notifySecretEnvURL: secretState(cfg.URL)}}
}

// notifyValidateURL never mentions the URL in its errors.
func notifyValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return errors.New("notify URL is not a valid absolute URL")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && notifyIsLoopback(u.Hostname()):
	default:
		return errors.New("notify URL must use https (http is allowed only for loopback hosts)")
	}
	return nil
}

func notifyIsLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func notifyCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 3 {
		return errNotifyRedirect
	}
	// For 301, 302 and 303, the client would turn the POST into a GET without
	// the event, and a 2xx reply would then count as delivered.
	if req.Response != nil && req.Response.StatusCode != http.StatusTemporaryRedirect && req.Response.StatusCode != http.StatusPermanentRedirect ||
		req.Method != via[0].Method {
		return errNotifyMethodRedirect
	}
	first := via[0].URL
	if !strings.EqualFold(req.URL.Host, first.Host) || (first.Scheme == "https" && req.URL.Scheme != "https") {
		return errNotifyRedirect
	}
	return nil
}

// StallAfter reports the queue stall threshold in force, 0 for a nil
// notifier or while queue_stalled is turned off.
func (n *notifier) StallAfter() time.Duration {
	if n == nil {
		return 0
	}
	rule := n.rule(incidentQueueStalled)
	if !rule.Enabled {
		return 0
	}
	return rule.After
}

// Notify records ev and queues it for every channel that admits it. Repeats of
// a condition inside the cooldown are suppressed per channel; a recovery
// clears the cooldown so the next occurrence notifies immediately, and is
// itself sent only where the problem was. A channel with too many pending
// deliveries drops the oldest of the lowest severity.
func (n *notifier) Notify(ev notifyEvent) {
	if n == nil {
		return
	}
	if ev.forget {
		n.forget(ev)
		return
	}
	now := n.cfg.now()
	if ev.Time.IsZero() {
		ev.Time = now
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		for _, t := range n.targetsLocked() {
			if t.enabled && t.channel != nil {
				n.countsLocked(t.id).dropped.Add(1)
			}
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyStoreTimeout)
	defer cancel()
	msg := newNotifyMessage(ev)
	rule := n.ruleFor(msg)
	if ev.Severity == "" {
		msg.Severity = rule.Severity
	}
	// A kind turned off opens no incident; its recovery still closes one left open, without a message.
	if !rule.Enabled && !msg.Resolved {
		return
	}
	ref, err := n.incidents.observe(ctx, msg, now)
	if err != nil {
		n.log.Warn("record incident", "kind", msg.Kind, "error", err)
	}
	// A silence or maintenance window keeps the incident and holds back its messages.
	held := n.held(msg, now)
	if !held.IsZero() && ref.ID != 0 && !msg.Resolved {
		if _, err := n.db.ExecContext(ctx, "UPDATE incidents SET silenced_until = ? WHERE id = ?", held.Unix(), ref.ID); err != nil {
			n.log.Warn("mark silenced incident", "error", err)
		}
	}
	if !rule.Enabled || !held.IsZero() {
		for _, sent := range n.lastSent {
			delete(sent, ev.key())
		}
		return
	}
	msg.attach(ref, n.cfg.PanelURL)
	key := ev.key()
	var queued []notifyQueued
	var quiet []int64
	wall := time.Now()
	for _, t := range n.targetsLocked() {
		stamp, ok := n.admitLocked(t, msg, rule, ref, key, now)
		switch {
		case !ok:
		case msg.Severity != severityCritical && t.quietAt(now):
			quiet = append(quiet, t.id)
		default:
			queued = append(queued, notifyQueued{channel: t.id, key: key, stamp: stamp, at: n.batchAtLocked(t.id, wall), batch: true})
		}
	}
	if len(quiet) > 0 {
		if err := n.hold(ctx, msg, quiet, now); err != nil {
			n.log.Warn("hold notification for quiet hours", "kind", string(ev.Kind), "error", err)
		}
	}
	if len(queued) == 0 {
		return
	}
	dropped, err := n.enqueue(ctx, msg, queued)
	if err != nil {
		n.log.Warn("queue notification", "kind", string(ev.Kind), "error", err)
		for _, q := range queued {
			n.countsLocked(q.channel).dropped.Add(1)
			n.forgetLocked(q.channel, q.key, q.stamp.UnixNano())
		}
		return
	}
	for _, d := range dropped {
		n.countsLocked(d.channel).dropped.Add(1)
		n.forgetLocked(d.channel, d.key, d.stamp)
	}
	n.signal()
}

// admitLocked decides whether channel t receives msg, and returns the cooldown
// stamp it recorded. It is the one place where deliveries are filtered:
// silences, quiet hours, maintenance windows and batching belong here.
func (n *notifier) admitLocked(t *notifyTarget, msg notifyMessage, rule alertKindRule, ref incidentRef, key string, now time.Time) (time.Time, bool) {
	if !t.enabled || t.channel == nil || !t.settings.accepts(msg) || !rule.sendsTo(t.id) {
		return time.Time{}, false
	}
	sent := n.lastSent[t.id]
	if sent == nil {
		sent = make(map[string]time.Time)
		n.lastSent[t.id] = sent
	}
	if msg.Resolved {
		if _, notified := sent[key]; !notified {
			return time.Time{}, false
		}
		delete(sent, key)
		return time.Time{}, true
	}
	// An acknowledged incident stops repeating; its recovery is still sent.
	if ref.Acked {
		return time.Time{}, false
	}
	if last, ok := sent[key]; ok && now.Sub(last) < rule.Cooldown {
		return time.Time{}, false
	}
	if len(sent) >= notifyMaxTracked {
		longest := n.rules.Load().longest
		for k, t := range sent {
			if now.Sub(t) >= longest {
				delete(sent, k)
			}
		}
	}
	sent[key] = now
	return now, true
}

// targetsLocked lists the channels in routing order: RUNQUILL_NOTIFY_URL, then panel channels by ID.
func (n *notifier) targetsLocked() []*notifyTarget {
	targets := make([]*notifyTarget, 0, len(n.targets)+1)
	if n.env != nil {
		targets = append(targets, n.env)
	}
	ids := make([]int64, 0, len(n.targets))
	for id := range n.targets {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		targets = append(targets, n.targets[id])
	}
	return targets
}

// target returns the channel with id, or nil.
func (n *notifier) target(id int64) *notifyTarget {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if id == 0 {
		return n.env
	}
	return n.targets[id]
}

func (n *notifier) countsLocked(id int64) *notifyCounts {
	c := n.counts[id]
	if c == nil {
		c = &notifyCounts{}
		n.counts[id] = c
	}
	return c
}

// forgetLocked clears the cooldown stamp of an undelivered event so the
// condition is reported again on its next occurrence.
func (n *notifier) forgetLocked(channel int64, key string, stamp int64) {
	if stamp == 0 {
		return
	}
	if last, ok := n.lastSent[channel][key]; ok && last.UnixNano() == stamp {
		delete(n.lastSent[channel], key)
	}
}

// reloadChannels reads the panel's channels again after a change.
func (n *notifier) reloadChannels(ctx context.Context) error {
	if n == nil {
		return nil
	}
	targets, err := loadNotifyTargets(ctx, n.db, n.cfg, n.log)
	if err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for id := range n.targets {
		if _, kept := targets[id]; !kept {
			delete(n.lastSent, id)
			delete(n.counts, id)
		}
	}
	n.targets = targets
	return nil
}

func (n *notifier) total(read func(*notifyCounts) uint64) uint64 {
	if n == nil {
		return 0
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var sum uint64
	for _, c := range n.counts {
		sum += read(c)
	}
	return sum
}

// Dropped counts deliveries discarded because a channel's backlog was full or the notifier closed.
func (n *notifier) Dropped() uint64 {
	return n.total(func(c *notifyCounts) uint64 { return c.dropped.Load() })
}

// Failed counts deliveries not accepted after all attempts.
func (n *notifier) Failed() uint64 {
	return n.total(func(c *notifyCounts) uint64 { return c.failed.Load() })
}

// Sent counts delivered notifications.
func (n *notifier) Sent() uint64 {
	return n.total(func(c *notifyCounts) uint64 { return c.sent.Load() })
}

// Close stops accepting events and waits until no delivery is pending. If ctx
// ends first, in-flight requests are cancelled, the deliveries they carried
// stay in the outbox for the next start, and ctx.Err() is returned.
func (n *notifier) Close(ctx context.Context) error {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	if !n.closed {
		n.closed = true
		close(n.closing)
	}
	n.mu.Unlock()
	var err error
	select {
	case <-n.done:
	case <-ctx.Done():
		n.cancel()
		<-n.done
		err = ctx.Err()
	}
	n.finish.Do(func() {
		n.cancel()
		<-n.maintDone
		if n.ownDB {
			n.db.Close()
		}
	})
	return err
}

// maintain resolves quiet one-shot incidents and deletes old incidents and
// delivery records until the notifier stops.
func (n *notifier) maintain() {
	defer close(n.maintDone)
	ticker := time.NewTicker(n.cfg.MaintainEvery)
	defer ticker.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-ticker.C:
			n.housekeep(n.ctx, n.cfg.now())
		}
	}
}

func (n *notifier) housekeep(ctx context.Context, now time.Time) {
	if err := n.incidents.maintain(ctx, now); err != nil && ctx.Err() == nil {
		n.log.Warn("maintain incidents", "error", err)
	}
	if _, err := n.pruneDeliveries(ctx, time.Now()); err != nil && ctx.Err() == nil {
		n.log.Warn("prune notification deliveries", "error", err)
	}
	if err := n.pruneSilences(ctx, now); err != nil && ctx.Err() == nil {
		n.log.Warn("prune silences", "error", err)
	}
	if err := n.markSilenced(ctx, now); err != nil && ctx.Err() == nil {
		n.log.Warn("mark silenced incidents", "error", err)
	}
	if err := n.flushHeld(ctx, now); err != nil && ctx.Err() == nil {
		n.log.Warn("send notifications held for quiet hours", "error", err)
	}
}

// writePrometheus writes the notification counters by channel and the open
// incidents by severity. A channel's counters restart with the manager.
func (n *notifier) writePrometheus(w io.Writer) {
	if n == nil {
		return
	}
	n.mu.Lock()
	ids := make([]int64, 0, len(n.counts)+len(n.targets)+1)
	if n.env != nil {
		ids = append(ids, 0)
	}
	for id := range n.targets {
		ids = append(ids, id)
	}
	for id := range n.counts {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	values := make([][3]uint64, len(ids))
	for i, id := range ids {
		c := n.countsLocked(id)
		values[i] = [3]uint64{c.sent.Load(), c.failed.Load(), c.dropped.Load()}
	}
	n.mu.Unlock()
	if len(ids) > 0 {
		for metric, help := range [3]string{"Notifications delivered, by channel.",
			"Notifications not delivered after all attempts, by channel.",
			"Notifications discarded because a channel's backlog was full or the manager was stopping, by channel."} {
			name := "runquill_notifications_" + [3]string{"sent", "failed", "dropped"}[metric] + "_total"
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)
			for i, id := range ids {
				fmt.Fprintf(w, "%s{channel=\"%s\"} %d\n", name, channelLabel(id), values[i][metric])
			}
		}
	}
	n.incidents.writePrometheus(w)
}

// notifyFleetInput is one observation of the fleet for deriveNotifyEvents.
type notifyFleetInput struct {
	Now             time.Time
	OldestQueuedAge time.Duration   // 0 when nothing is queued
	StallAfter      time.Duration   // stall threshold; <= 0 disables stall events
	HostsOnline     map[string]bool // per Docker host or worker; absent hosts are forgotten
}

// notifyFleetState is carried between deriveNotifyEvents calls; start with the zero value.
type notifyFleetState struct {
	Stalled bool
	Offline map[string]bool
}

// deriveNotifyEvents is pure: it returns the events for this observation and
// the next state, without modifying prev or in. Problem events (queue_stalled,
// host_offline) are emitted on every call while the condition persists, so
// the notifier's cooldown decides when to re-notify; recovery events are
// emitted once, on the transition back to healthy. Output is ordered: queue
// first, then hosts sorted by name.
func deriveNotifyEvents(prev notifyFleetState, in notifyFleetInput) ([]notifyEvent, notifyFleetState) {
	var events []notifyEvent
	next := notifyFleetState{Offline: make(map[string]bool)}
	if in.StallAfter > 0 && in.OldestQueuedAge > in.StallAfter {
		next.Stalled = true
		events = append(events, notifyEvent{Kind: notifyQueueStalled, Waiting: in.OldestQueuedAge,
			Threshold: in.StallAfter, Time: in.Now})
	} else if prev.Stalled {
		events = append(events, notifyEvent{Kind: notifyQueueRecovered, Time: in.Now})
	}
	hosts := make([]string, 0, len(in.HostsOnline))
	for host := range in.HostsOnline {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		switch {
		case !in.HostsOnline[host]:
			next.Offline[host] = true
			events = append(events, notifyEvent{Kind: notifyHostOffline, Host: host, Time: in.Now})
		case prev.Offline[host]:
			events = append(events, notifyEvent{Kind: notifyHostRecovered, Host: host, Time: in.Now})
		}
	}
	return events, next
}

// fleetAlerts turns scheduler observations into notifications. The scheduler
// holds it by pointer because every tick runs on a copy of the scheduler.
type fleetAlerts struct {
	notifier *notifier
	state    notifyFleetState
	// seeded is set once the state starts from the incidents still open, so a
	// restarted manager closes them when their condition has cleared.
	seeded bool

	// The detectors in alerts.go; launches also change while launches settle.
	mu             sync.Mutex
	launches       map[string]*launchStreak // by scope
	saturatedSince time.Time                // zero while the fleet is not saturated
	saturatedOpen  bool
	warmShort      map[string]time.Time // hosts below their warm target, since when
	warmOpen       map[string]bool
}

func (a *fleetAlerts) observe(ctx context.Context, q *queue, obs fleetObservation) error {
	if a == nil || a.notifier == nil {
		return nil
	}
	if !a.seeded {
		state, err := a.notifier.incidents.fleetState(ctx)
		if err != nil {
			return err
		}
		if err := a.seedFleet(ctx); err != nil {
			return err
		}
		a.state, a.seeded = state, true
	}
	now, hosts := obs.now, obs.hosts
	age, waiting, err := q.waitingJobs(ctx, now, obs.capped)
	if err != nil {
		return err
	}
	online := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		online[host.Name] = host.Containers != nil
	}
	events, next := deriveNotifyEvents(a.state, notifyFleetInput{Now: now, OldestQueuedAge: age,
		StallAfter: a.notifier.StallAfter(), HostsOnline: online})
	events = append(events, a.observeFleet(obs, waiting)...)
	// A host removed while offline is forgotten without a recovery.
	for host := range a.state.Offline {
		if _, observed := online[host]; !observed {
			a.notifier.forget(notifyEvent{Kind: notifyHostRecovered, Host: host, Time: now})
		}
	}
	a.state = next
	for _, ev := range events {
		a.notifier.Notify(ev)
	}
	return nil
}

// forget resolves the incident a recovery event names without notifying, and
// clears its cooldown, for a condition that ended because its subject is gone.
func (n *notifier) forget(ev notifyEvent) {
	if n == nil {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = n.cfg.now()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), notifyStoreTimeout)
	defer cancel()
	if _, err := n.incidents.observe(ctx, newNotifyMessage(ev), ev.Time); err != nil {
		n.log.Warn("record incident", "kind", string(ev.Kind), "error", err)
	}
	for _, sent := range n.lastSent {
		delete(sent, ev.key())
	}
}

func (a *fleetAlerts) jobFailed(j job, now time.Time, reason string) {
	if a == nil {
		return
	}
	a.notifier.Notify(notifyEvent{Kind: notifyJobFailed, Repository: j.repository, Job: j.route,
		JobID: j.id, Reason: reason, Time: now})
}

// notifyReasonLimit keeps an error quoted in a notification short.
const notifyReasonLimit = 300

func notifyReason(s string) string {
	if r := []rune(s); len(r) > notifyReasonLimit {
		return string(r[:notifyReasonLimit]) + "…"
	}
	return s
}

// backupObserved notifies about a finished scheduled backup run from its status: backup_failed while the local
// backup or the S3 upload fails, and backup_recovered once both succeed again. The errors are already redacted.
func (n *notifier) backupObserved(s backupSnapshot) {
	switch {
	case s.Error != "":
		n.Notify(notifyEvent{Kind: notifyBackupFailed, Reason: notifyReason(s.Error)})
	case s.Remote == "failed":
		n.Notify(notifyEvent{Kind: notifyBackupFailed,
			Reason: notifyReason(fmt.Sprintf("S3 upload with %d backups pending: %s", s.RemotePending, s.RemoteError))})
	default:
		n.Notify(notifyEvent{Kind: notifyBackupRecovered})
	}
}

// notifyOutcome passes the outcome of a scheduled backup run to the notifier. runScheduledBackup defers it
// before its recover, so it runs last and also sees the error of a run that panicked.
func (d *backupScheduleDeps) notifyOutcome(ctx context.Context) {
	if d.notify == nil || ctx.Err() != nil {
		return
	}
	d.notify.backupObserved(d.status.Snapshot())
}

const (
	// githubAlertAfter is how long GitHub must keep failing before github_unreachable is sent.
	githubAlertAfter = 10 * time.Minute
	githubAlertEvery = 30 * time.Second
)

// githubProblem reports why the manager cannot use GitHub, or "" when it can. It reads what the GitHub client
// already records: App authentication refused with HTTP 401 or 403, and a rate limit still in force.
//
// The manager authenticates only when it needs a token, so a failed attempt can stay the latest one for hours
// on an idle manager. A failure counts only while it is younger than githubAlertAfter: a single stale failure
// then never lasts long enough to alert, while a manager that keeps trying and failing does.
func githubProblem(api *github, now time.Time) string {
	if api.ready.recentAuthFailure(now, githubAlertAfter) {
		return "GitHub App authentication is failing"
	}
	if until := api.backoffUntil(now); !until.IsZero() {
		return "GitHub API rate limit in force until " + until.UTC().Format(time.RFC3339)
	}
	return ""
}

// recentAuthFailure reports whether the latest GitHub App authentication failed, less than within before now.
func (r *readiness) recentAuthFailure(now time.Time, within time.Duration) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.authFailed && now.Sub(r.authAt) < within
}

// githubAlerts turns periodic githubProblem observations into notifications. Like deriveNotifyEvents, it
// returns the problem event on every observation while the failure lasts and leaves repeats to the cooldown.
type githubAlerts struct {
	since       time.Time // start of the current failure; zero while GitHub works
	unreachable bool
	// after is how long a failure lasts before it is reported; 0 is githubAlertAfter.
	after time.Duration
}

func (a *githubAlerts) observe(now time.Time, problem string) []notifyEvent {
	if problem == "" {
		a.since = time.Time{}
		if !a.unreachable {
			return nil
		}
		a.unreachable = false
		return []notifyEvent{{Kind: notifyGitHubRecovered, Time: now}}
	}
	if a.since.IsZero() {
		a.since = now
	}
	if now.Sub(a.since) < cmp.Or(a.after, githubAlertAfter) {
		return nil
	}
	a.unreachable = true
	return []notifyEvent{{Kind: notifyGitHubUnreachable, Reason: problem, Waiting: now.Sub(a.since), Time: now}}
}
