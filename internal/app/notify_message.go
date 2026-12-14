package app

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A notifyMessage is one notification independent of the channel that sends it.
// It keeps the legacy event fields, so the RUNQUILL_NOTIFY_URL channel posts the
// same payload as before, and adds the incident it opens or resolves. Channels
// turn it into localized text with notifyMessage.text.

const (
	severityCritical = "critical"
	severityWarning  = "warning"
	severityInfo     = "info"

	notifyLocaleEnglish = "en"
	notifyLocaleKorean  = "ko"

	// notifyDetailFull quotes error text; notifyDetailCodes replaces it with
	// the codes API tokens read (classifyError), for channels many people see.
	notifyDetailFull  = "full"
	notifyDetailCodes = "codes"

	// notifyTestKind marks a test message sent from the panel.
	notifyTestKind = "test"
)

var notifySeverities = []string{severityInfo, severityWarning, severityCritical}

// severityRank orders severities for channel filters and the outbox, which
// drops the lowest first. Unknown severities rank as info.
func severityRank(severity string) int {
	switch severity {
	case severityCritical:
		return 2
	case severityWarning:
		return 1
	}
	return 0
}

// incidentKind describes the problem one incident kind reports.
type incidentKind struct {
	severity string
	// title is stored with the incident; the panel translates it.
	title string
	// oneShot kinds have no recovery event: their incident resolves after
	// incidentEventQuiet without a new occurrence.
	oneShot bool
	// series are the metric series that show the problem.
	series []string
}

const (
	incidentQueueStalled      = "queue_stalled"
	incidentHostOffline       = "host_offline"
	incidentJobFailed         = "job_failed"
	incidentBackupFailed      = "backup_failed"
	incidentGitHubUnreachable = "github_unreachable"
)

var incidentKinds = map[string]incidentKind{
	incidentQueueStalled: {severity: severityWarning, title: "Queue stalled",
		series: []string{"queue.oldest_wait", "queue.ready", "slots.used"}},
	incidentHostOffline: {severity: severityCritical, title: "Host offline",
		series: []string{"hosts.offline", "slots.reserved"}},
	incidentJobFailed: {severity: severityWarning, title: "Job failed", oneShot: true,
		series: []string{"jobs.finished"}},
	incidentBackupFailed: {severity: severityCritical, title: "Scheduled backup failed"},
	incidentGitHubUnreachable: {severity: severityCritical, title: "GitHub unreachable",
		series: []string{"github.rate_remaining"}},
}

// incidentKindNames lists the kinds a channel filter may name, in a fixed order.
var incidentKindNames = []string{incidentQueueStalled, incidentHostOffline, incidentJobFailed,
	incidentBackupFailed, incidentGitHubUnreachable}

// incident maps a legacy event to the incident it opens or, for a recovery, resolves.
func (e notifyEvent) incident() (kind, scope string, resolved bool) {
	switch e.Kind {
	case notifyQueueStalled, notifyQueueRecovered:
		kind = incidentQueueStalled
	case notifyHostOffline, notifyHostRecovered:
		kind, scope = incidentHostOffline, "host:"+e.Host
	case notifyJobFailed:
		kind, scope = incidentJobFailed, "repo:"+e.Repository
	case notifyBackupFailed, notifyBackupRecovered:
		kind = incidentBackupFailed
	case notifyGitHubUnreachable, notifyGitHubRecovered:
		kind = incidentGitHubUnreachable
	}
	return kind, scope, e.recovery()
}

type notifyMessage struct {
	Event    notifyKind `json:"event"`
	Kind     string     `json:"kind"`
	Severity string     `json:"severity"`
	Resolved bool       `json:"resolved,omitempty"`
	Scope    string     `json:"scope,omitempty"`
	Time     time.Time  `json:"time"`

	Host       string        `json:"host,omitempty"`
	Repository string        `json:"repository,omitempty"`
	Job        string        `json:"job,omitempty"`
	JobID      int64         `json:"job_id,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Waiting    time.Duration `json:"waiting,omitempty"`
	Threshold  time.Duration `json:"threshold,omitempty"`

	Incident    int64     `json:"incident,omitempty"`
	Occurrences int       `json:"occurrences,omitempty"`
	OpenedAt    time.Time `json:"opened_at,omitzero"`
	// PanelURL links to the incident when RUNQUILL_PANEL_URL is set.
	PanelURL string `json:"panel_url,omitempty"`

	// Delivery is the outbox delivery ID, set just before rendering.
	Delivery string `json:"-"`
}

func newNotifyMessage(ev notifyEvent) notifyMessage {
	kind, scope, resolved := ev.incident()
	severity := severityInfo
	if k, ok := incidentKinds[kind]; ok {
		severity = k.severity
	}
	return notifyMessage{Event: ev.Kind, Kind: kind, Severity: severity, Resolved: resolved, Scope: scope, Time: ev.Time,
		Host: ev.Host, Repository: ev.Repository, Job: ev.Job, JobID: ev.JobID, Reason: ev.Reason,
		Waiting: ev.Waiting, Threshold: ev.Threshold}
}

// event returns the legacy event, for the RUNQUILL_NOTIFY_URL payload.
func (m notifyMessage) event() notifyEvent {
	return notifyEvent{Kind: m.Event, Host: m.Host, Repository: m.Repository, Job: m.Job, JobID: m.JobID,
		Reason: m.Reason, Waiting: m.Waiting, Threshold: m.Threshold, Time: m.Time}
}

// attach records the incident an event touched and the panel link to it.
func (m *notifyMessage) attach(ref incidentRef, panelURL string) {
	if ref.ID == 0 {
		return
	}
	m.Incident, m.Occurrences, m.OpenedAt = ref.ID, ref.Occurrences, ref.OpenedAt
	if panelURL != "" {
		m.PanelURL = panelURL + "/#/incidents/" + strconv.FormatInt(ref.ID, 10)
	}
}

// flapping reports whether the incident reopened after it had resolved.
func (m notifyMessage) flapping() bool { return m.Occurrences > 1 }

// duration is how long a resolved incident was open.
func (m notifyMessage) duration() time.Duration {
	if !m.Resolved || m.OpenedAt.IsZero() || m.Time.Before(m.OpenedAt) {
		return 0
	}
	return m.Time.Sub(m.OpenedAt)
}

func notifyTestMessage(now time.Time) notifyMessage {
	return notifyMessage{Event: notifyKind(notifyTestKind), Kind: notifyTestKind, Severity: severityInfo, Time: now}
}

// notifyText is a message in one language and detail level.
type notifyText struct {
	// Title names the problem and its subject, without the severity marker.
	Title   string
	Summary string
	Fields  []notifyField
	// LinkLabel is the label of the panel link; Link is empty without one.
	Link, LinkLabel string
}

type notifyField struct{ Name, Value string }

// Badge is the leading severity marker of plain text renderings, such as "🔴 [critical]".
func (m notifyMessage) Badge() string {
	if m.Resolved {
		return "✅ [resolved]"
	}
	switch m.Severity {
	case severityCritical:
		return "🔴 [critical]"
	case severityWarning:
		return "🟠 [warning]"
	}
	return "🔵 [info]"
}

// Emoji is the severity marker alone, for headers that state the title only.
func (m notifyMessage) Emoji() string {
	badge, _, _ := strings.Cut(m.Badge(), " ")
	return badge
}

var notifyTitles = map[notifyKind][2]string{ // English, Korean
	notifyQueueStalled:      {"Queue stalled", "대기열 정체"},
	notifyQueueRecovered:    {"Queue recovered", "대기열 정상화"},
	notifyHostOffline:       {"Host offline", "호스트 오프라인"},
	notifyHostRecovered:     {"Host back online", "호스트 복구"},
	notifyJobFailed:         {"Job failed", "작업 실패"},
	notifyBackupFailed:      {"Scheduled backup failed", "예약 백업 실패"},
	notifyBackupRecovered:   {"Scheduled backups recovered", "예약 백업 정상화"},
	notifyGitHubUnreachable: {"GitHub unreachable", "GitHub 연결 불가"},
	notifyGitHubRecovered:   {"GitHub reachable again", "GitHub 연결 복구"},
	notifyTestKind:          {"Test notification", "테스트 알림"},
}

// text renders m in locale (notifyLocaleKorean or English) at detail.
func (m notifyMessage) text(locale, detail string) notifyText {
	ko := locale == notifyLocaleKorean
	pick := func(en, kr string) string {
		if ko {
			return kr
		}
		return en
	}
	title := string(m.Event)
	if names, ok := notifyTitles[m.Event]; ok {
		title = pick(names[0], names[1])
	}
	switch {
	case m.Host != "":
		title += ": " + m.Host
	case m.Repository != "":
		title += ": " + m.Repository
	}
	reason := m.Reason
	if detail == notifyDetailCodes {
		reason = notifyReasonCode(m.Event, reason)
	}
	withReason := func(sentence string) string {
		if reason == "" {
			return sentence + "."
		}
		return sentence + ": " + reason
	}
	var summary string
	switch m.Event {
	case notifyQueueStalled:
		summary = pick(fmt.Sprintf("The oldest queued job has waited %s (threshold %s).",
			notifyDuration(m.Waiting, locale), notifyDuration(m.Threshold, locale)),
			fmt.Sprintf("가장 오래 기다린 작업이 %s째 기다리고 있습니다(기준 %s).",
				notifyDuration(m.Waiting, locale), notifyDuration(m.Threshold, locale)))
	case notifyQueueRecovered:
		summary = pick("Queued jobs are starting again.", "대기 중인 작업이 다시 시작되고 있습니다.")
	case notifyHostOffline:
		summary = pick("Runquill cannot read this host's runner inventory. Its runner slots stay reserved until it answers again.",
			"이 호스트의 러너 목록을 읽지 못했습니다. 다시 응답할 때까지 러너 슬롯을 그대로 잡아 둡니다.")
	case notifyHostRecovered:
		summary = pick("The host answers again.", "호스트가 다시 응답합니다.")
	case notifyJobFailed:
		job := strconv.Quote(m.Job)
		summary = withReason(pick(fmt.Sprintf("Runquill marked job %s (%d) failed", job, m.JobID),
			fmt.Sprintf("Runquill이 작업 %s(%d)을(를) 실패로 기록했습니다", job, m.JobID)))
	case notifyBackupFailed:
		summary = withReason(pick("The scheduled backup or its S3 upload failed", "예약 백업이나 S3 업로드가 실패했습니다"))
	case notifyBackupRecovered:
		summary = pick("Scheduled backups and uploads succeed again.", "예약 백업과 업로드가 다시 성공합니다.")
	case notifyGitHubUnreachable:
		summary = withReason(pick("GitHub has been unavailable for "+notifyDuration(m.Waiting, locale),
			"GitHub에 "+notifyDuration(m.Waiting, locale)+" 동안 접근하지 못했습니다"))
	case notifyGitHubRecovered:
		summary = pick("GitHub API access recovered.", "GitHub API에 다시 접근할 수 있습니다.")
	case notifyTestKind:
		summary = pick("This channel is set up correctly. Runquill sends fleet alerts here.",
			"채널 설정이 올바릅니다. Runquill이 이 채널로 운영 알림을 보냅니다.")
	}
	if d := m.duration(); d > 0 {
		summary += pick(" It was open for "+notifyDuration(d, locale)+".", " "+notifyDuration(d, locale)+" 동안 열려 있었습니다.")
	}

	severity := m.Severity
	if m.Resolved {
		severity = "resolved"
	}
	fields := []notifyField{{pick("Severity", "심각도"), severity}}
	if m.Kind != notifyTestKind {
		fields = append(fields, notifyField{pick("Scope", "범위"), notifyScopeLabel(m.Scope, ko)})
	}
	if m.Incident != 0 {
		fields = append(fields, notifyField{pick("Incident", "인시던트"), "#" + strconv.FormatInt(m.Incident, 10)})
	}
	if m.flapping() {
		fields = append(fields, notifyField{pick("Occurrences", "발생 횟수"),
			pick(fmt.Sprintf("%d (flapping)", m.Occurrences), fmt.Sprintf("%d번(흔들림)", m.Occurrences))})
	}
	text := notifyText{Title: title, Summary: summary, Fields: fields}
	if m.PanelURL != "" {
		text.Link, text.LinkLabel = m.PanelURL, pick("Open in panel", "패널에서 보기")
	}
	return text
}

// notifyScopeLabel names a scope such as "host:ssh://a" for people.
func notifyScopeLabel(scope string, ko bool) string {
	kind, name, _ := strings.Cut(scope, ":")
	switch {
	case scope == "" && ko:
		return "매니저 전체"
	case scope == "":
		return "whole manager"
	case kind == "host" && ko:
		return "호스트 " + name
	case kind == "host":
		return "host " + name
	case kind == "repo" && ko:
		return "저장소 " + name
	case kind == "repo":
		return "repository " + name
	case kind == "pool" && ko:
		return "풀 " + name
	case kind == "pool":
		return "pool " + name
	}
	return scope
}

// notifyReasonCode replaces the error text an event quotes with a code, as
// API token callers read it. A failed job's reason is Runquill's own sentence,
// and only the last error an expired job quotes is classified.
func notifyReasonCode(kind notifyKind, reason string) string {
	if reason == "" {
		return ""
	}
	if kind == notifyJobFailed {
		head, last, quoted := strings.Cut(reason, failureLastError)
		if !quoted {
			return reason
		}
		return head + failureLastError + classifyError(last)
	}
	return classifyError(reason)
}

// notifyDuration writes d coarsely, such as "1h 5m" or "1시간 5분".
func notifyDuration(d time.Duration, locale string) string {
	d = d.Round(time.Second)
	units := [4]string{"d", "h", "m", "s"}
	if locale == notifyLocaleKorean {
		units = [4]string{"일", "시간", "분", "초"}
	}
	join := func(a int64, ua string, b int64, ub string) string {
		s := strconv.FormatInt(a, 10) + ua
		if b > 0 {
			s += " " + strconv.FormatInt(b, 10) + ub
		}
		return s
	}
	seconds := int64(d / time.Second)
	switch {
	case seconds < 60:
		return strconv.FormatInt(max(seconds, 0), 10) + units[3]
	case seconds < 3600:
		return join(seconds/60, units[2], 0, "")
	case seconds < 86400:
		return join(seconds/3600, units[1], seconds%3600/60, units[2])
	}
	return join(seconds/86400, units[0], seconds%86400/3600, units[1])
}
