package app

import (
	"cmp"
	"fmt"
	"math"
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
	incidentLaunchFailing     = "launch_failing"
	incidentJobOOM            = "job_oom"
	incidentImagePullFailed   = "image_pull_failed"
	incidentCapacitySaturated = "capacity_saturated"
	incidentWarmTargetUnmet   = "warm_target_unmet"
	incidentGitHubRateLow     = "github_rate_low"
	incidentAuthFailures      = "auth_failures"
	incidentBackupStale       = "backup_stale"
	incidentCostBudget        = "cost_budget"
	incidentJobConclusion     = "job_conclusion"
	incidentAudit             = "audit"
	incidentManagerStarted    = "manager_started"
	// incidentRule is a user threshold rule's incident; its title is the rule's name.
	incidentRule = "rule"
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
	incidentLaunchFailing: {severity: severityWarning, title: "Runner launches failing",
		series: []string{"queue.retry", "runners.running"}},
	incidentJobOOM: {severity: severityInfo, title: "Job ran out of memory", oneShot: true,
		series: []string{"jobs.finished.failure"}},
	incidentImagePullFailed: {severity: severityWarning, title: "Runner image pull failed"},
	incidentCapacitySaturated: {severity: severityWarning, title: "Runner capacity saturated",
		series: []string{"slots.used", "slots.limit", "queue.ready", "queue.oldest_wait"}},
	incidentWarmTargetUnmet: {severity: severityInfo, title: "Warm runners below target",
		series: []string{"runners.warm_idle"}},
	incidentGitHubRateLow: {severity: severityWarning, title: "GitHub rate limit low",
		series: []string{"github.rate_remaining"}},
	incidentAuthFailures: {severity: severityWarning, title: "Repeated authentication failures", oneShot: true},
	incidentBackupStale:  {severity: severityWarning, title: "Scheduled backup overdue"},
	incidentCostBudget:   {severity: severityInfo, title: "Cost over budget", oneShot: true},
	incidentJobConclusion: {severity: severityInfo, title: "Job failed on GitHub", oneShot: true,
		series: []string{"jobs.finished.failure"}},
	incidentAudit:          {severity: severityInfo, title: "Audited change", oneShot: true},
	incidentManagerStarted: {severity: severityInfo, title: "Manager started", oneShot: true},
	incidentRule:           {severity: severityWarning, title: "Threshold rule"},
}

// incidentKindNames lists the kinds a channel filter may name, in a fixed order.
var incidentKindNames = []string{incidentQueueStalled, incidentHostOffline, incidentJobFailed,
	incidentBackupFailed, incidentGitHubUnreachable, incidentLaunchFailing, incidentJobOOM, incidentImagePullFailed,
	incidentCapacitySaturated, incidentWarmTargetUnmet, incidentGitHubRateLow, incidentAuthFailures,
	incidentBackupStale, incidentCostBudget, incidentJobConclusion, incidentAudit, incidentManagerStarted, incidentRule}

// incident maps an event to the incident it opens or, for a recovery, resolves.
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
	case notifyLaunchFailing, notifyLaunchRecovered:
		kind, scope = incidentLaunchFailing, launchScope(e.Host, e.Pool)
	case notifyJobOOM:
		// Out-of-memory kills of one pool share an incident.
		kind, scope = incidentJobOOM, "pool:"+cmp.Or(e.Pool, defaultWorkerPool)
	case notifyImagePullFailed, notifyImagePullRecovered:
		kind, scope = incidentImagePullFailed, "host:"+e.Host+" image:"+e.Subject
	case notifyCapacitySaturated, notifyCapacityRecovered:
		kind = incidentCapacitySaturated
	case notifyWarmTargetUnmet, notifyWarmTargetMet:
		kind, scope = incidentWarmTargetUnmet, "host:"+e.Host
	case notifyGitHubRateLow, notifyGitHubRateRecovered:
		kind = incidentGitHubRateLow
	case notifyAuthFailures:
		kind, scope = incidentAuthFailures, "surface:"+e.Subject+" client:"+e.Detail
	case notifyBackupStale, notifyBackupFresh:
		kind = incidentBackupStale
	case notifyCostBudget:
		kind, scope = incidentCostBudget, "budget:"+e.Subject
	case notifyJobConclusion:
		kind, scope = incidentJobConclusion, "repo:"+e.Repository
	case notifyAudit:
		kind = incidentAudit
	case notifyManagerStarted:
		kind = incidentManagerStarted
	case notifyRuleTriggered, notifyRuleRecovered:
		kind, scope = incidentRule, strings.TrimSpace("rule:"+strconv.FormatInt(e.Rule, 10)+" "+e.Detail)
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
	Pool       string        `json:"pool,omitempty"`
	Repository string        `json:"repository,omitempty"`
	Job        string        `json:"job,omitempty"`
	JobID      int64         `json:"job_id,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Waiting    time.Duration `json:"waiting,omitempty"`
	Threshold  time.Duration `json:"threshold,omitempty"`
	Subject    string        `json:"subject,omitempty"`
	Detail     string        `json:"detail,omitempty"`
	Actor      string        `json:"actor,omitempty"`
	Unit       string        `json:"unit,omitempty"`
	Value      float64       `json:"value,omitempty"`
	Limit      float64       `json:"limit,omitempty"`
	Count      int           `json:"count,omitempty"`
	// Rule is the user rule a "rule" incident comes from, and Title its name.
	Rule  int64  `json:"rule,omitempty"`
	Title string `json:"title,omitempty"`

	Incident    int64     `json:"incident,omitempty"`
	Occurrences int       `json:"occurrences,omitempty"`
	OpenedAt    time.Time `json:"opened_at,omitzero"`
	// PanelURL links to the incident when RUNQUILL_PANEL_URL is set.
	PanelURL string `json:"panel_url,omitempty"`

	// Batch lists the events a "batch" message joins, or a digest's held messages.
	Batch []notifyMessage `json:"batch,omitempty"`
	// Digest is what a "digest" message reports.
	Digest *notifyDigest `json:"digest,omitempty"`

	// Delivery is the outbox delivery ID, set just before rendering.
	Delivery string `json:"-"`
}

func newNotifyMessage(ev notifyEvent) notifyMessage {
	kind, scope, resolved := ev.incident()
	severity := severityInfo
	if k, ok := incidentKinds[kind]; ok {
		severity = k.severity
	}
	if ev.Severity != "" {
		severity = ev.Severity
	}
	return notifyMessage{Event: ev.Kind, Kind: kind, Severity: severity, Resolved: resolved, Scope: scope, Time: ev.Time,
		Host: ev.Host, Pool: ev.Pool, Repository: ev.Repository, Job: ev.Job, JobID: ev.JobID, Reason: ev.Reason,
		Waiting: ev.Waiting, Threshold: ev.Threshold, Subject: ev.Subject, Detail: ev.Detail, Actor: ev.Actor,
		Unit: ev.Unit, Value: ev.Value, Limit: ev.Limit, Count: ev.Count, Rule: ev.Rule, Title: ev.Title}
}

// event returns the legacy event, for the RUNQUILL_NOTIFY_URL payload.
func (m notifyMessage) event() notifyEvent {
	return notifyEvent{Kind: m.Event, Host: m.Host, Pool: m.Pool, Repository: m.Repository, Job: m.Job, JobID: m.JobID,
		Reason: m.Reason, Waiting: m.Waiting, Threshold: m.Threshold, Subject: m.Subject, Detail: m.Detail,
		Actor: m.Actor, Unit: m.Unit, Value: m.Value, Limit: m.Limit, Count: m.Count, Rule: m.Rule, Title: m.Title,
		Severity: m.Severity, Time: m.Time}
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

	notifyLaunchFailing:       {"Runner launches failing", "러너 시작 실패 반복"},
	notifyLaunchRecovered:     {"Runner launches recovered", "러너 시작 정상화"},
	notifyJobOOM:              {"Job ran out of memory", "작업 메모리 부족"},
	notifyImagePullFailed:     {"Runner image pull failed", "러너 이미지 받기 실패"},
	notifyImagePullRecovered:  {"Runner image ready", "러너 이미지 준비됨"},
	notifyCapacitySaturated:   {"Runner capacity saturated", "러너 용량 포화"},
	notifyCapacityRecovered:   {"Runner capacity available", "러너 용량 회복"},
	notifyWarmTargetUnmet:     {"Warm runners below target", "예열 러너 부족"},
	notifyWarmTargetMet:       {"Warm runners at target", "예열 러너 정상화"},
	notifyGitHubRateLow:       {"GitHub rate limit low", "GitHub 호출 한도 부족"},
	notifyGitHubRateRecovered: {"GitHub rate limit recovered", "GitHub 호출 한도 회복"},
	notifyAuthFailures:        {"Repeated authentication failures", "인증 실패 반복"},
	notifyBackupStale:         {"Scheduled backup overdue", "예약 백업 지연"},
	notifyBackupFresh:         {"Scheduled backups current", "예약 백업 정상화"},
	notifyCostBudget:          {"Cost over budget", "비용 예산 초과"},
	notifyJobConclusion:       {"Job failed on GitHub", "GitHub 작업 실패"},
	notifyAudit:               {"Audited change", "감사 기록 변경"},
	notifyManagerStarted:      {"Manager started", "매니저 시작"},
	notifyRuleTriggered:       {"Threshold rule", "임계값 규칙"},
	notifyRuleRecovered:       {"Threshold rule recovered", "임계값 규칙 정상화"},
}

// notifyConclusions names the job conclusions job_conclusion reports.
var notifyConclusions = map[string][2]string{ // English, Korean
	"failure":         {"failed", "실패"},
	"timed_out":       {"timed out", "시간 초과"},
	"startup_failure": {"failed to start", "시작 실패"},
	"cancelled":       {"was cancelled", "취소"},
}

// text renders m in locale (notifyLocaleKorean or English) at detail.
func (m notifyMessage) text(locale, detail string) notifyText {
	if m.Digest != nil {
		return m.digestText(locale, detail)
	}
	if len(m.Batch) > 0 {
		return m.batchText(locale, detail)
	}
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
	case m.Title != "" && m.Resolved:
		title = m.Title + pick(" recovered", " 정상화")
	case m.Title != "":
		title = m.Title
	case m.Host != "":
		title += ": " + m.Host
	case m.Repository != "":
		title += ": " + m.Repository
	case m.Event == notifyLaunchFailing || m.Event == notifyLaunchRecovered:
		title += ": " + cmp.Or(m.Pool, defaultWorkerPool)
	case m.Event == notifyAudit || m.Event == notifyManagerStarted:
		title += ": " + m.Subject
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
	case notifyLaunchFailing:
		where := notifyScopeLabel(launchScope(m.Host, m.Pool), ko)
		summary = withReason(pick(fmt.Sprintf("%d runner launches in a row failed on %s", m.Count, where),
			fmt.Sprintf("%s에서 러너 시작이 %d번 연속 실패했습니다", where, m.Count)))
	case notifyLaunchRecovered:
		summary = pick("Runners launch again.", "러너가 다시 시작됩니다.")
	case notifyJobOOM:
		job, pool := strconv.Quote(m.Job), cmp.Or(m.Pool, defaultWorkerPool)
		summary = pick(fmt.Sprintf("Job %s (%d) in %s ran out of memory in pool %s. Give the job a larger memory class or the pool more memory.",
			job, m.JobID, m.Repository, pool),
			fmt.Sprintf("%s의 작업 %s(%d)이(가) 풀 %s에서 메모리가 부족해 종료되었습니다. 작업의 메모리 등급이나 풀의 메모리를 늘리세요.",
				m.Repository, job, m.JobID, pool))
	case notifyImagePullFailed:
		summary = withReason(pick("Runquill could not pull runner image "+m.Subject, "러너 이미지 "+m.Subject+"을(를) 받지 못했습니다"))
	case notifyImagePullRecovered:
		summary = pick("Runner image "+m.Subject+" is ready.", "러너 이미지 "+m.Subject+"이(가) 준비되었습니다.")
	case notifyCapacitySaturated:
		summary = pick(fmt.Sprintf("%s of runner slots have been in use for %s while %d jobs wait (threshold %s).",
			percent(m.Value), notifyDuration(m.Waiting, locale), m.Count, percent(m.Limit)),
			fmt.Sprintf("러너 슬롯의 %s를 %s째 쓰고 있고 작업 %d개가 기다립니다(기준 %s).",
				percent(m.Value), notifyDuration(m.Waiting, locale), m.Count, percent(m.Limit)))
	case notifyCapacityRecovered:
		summary = pick("Runner slots are free again.", "러너 슬롯에 다시 여유가 있습니다.")
	case notifyWarmTargetUnmet:
		summary = pick(fmt.Sprintf("The host keeps %d of %d warm runners.", int(m.Value), int(m.Limit)),
			fmt.Sprintf("예열 러너가 목표 %d개 중 %d개뿐입니다.", int(m.Limit), int(m.Value)))
	case notifyWarmTargetMet:
		summary = pick("The host keeps its warm runners again.", "예열 러너가 다시 목표만큼 있습니다.")
	case notifyGitHubRateLow:
		summary = pick(fmt.Sprintf("%s of the GitHub API rate limit is left (threshold %s).", percent(m.Value), percent(m.Limit)),
			fmt.Sprintf("GitHub API 호출 한도가 %s 남았습니다(기준 %s).", percent(m.Value), percent(m.Limit)))
	case notifyGitHubRateRecovered:
		summary = pick("The GitHub API rate limit has room again.", "GitHub API 호출 한도에 다시 여유가 있습니다.")
	case notifyAuthFailures:
		summary = pick(fmt.Sprintf("Runquill refuses client %s for a while after repeated %s authentication failures.", m.Detail, m.Subject),
			fmt.Sprintf("%s 인증이 계속 실패해 클라이언트 %s을(를) 한동안 거부합니다.", m.Subject, m.Detail))
	case notifyBackupStale:
		summary = pick(fmt.Sprintf("The last scheduled backup succeeded %s ago (threshold %s).",
			notifyDuration(m.Waiting, locale), notifyDuration(m.Threshold, locale)),
			fmt.Sprintf("마지막 예약 백업 성공이 %s 전입니다(기준 %s).",
				notifyDuration(m.Waiting, locale), notifyDuration(m.Threshold, locale)))
	case notifyBackupFresh:
		summary = pick("Scheduled backups succeed on time again.", "예약 백업이 다시 제때 성공합니다.")
	case notifyCostBudget:
		period := pick("Today's (UTC)", "오늘(UTC)")
		if m.Subject == costBudgetMonthly {
			period = pick("This month's (UTC)", "이번 달(UTC)")
		}
		summary = pick(fmt.Sprintf("%s cost is %s %s, over the budget of %s %s.", period,
			formatMoney(m.Value, m.Unit), m.Unit, formatMoney(m.Limit, m.Unit), m.Unit),
			fmt.Sprintf("%s 비용이 %s %s로 예산 %s %s을(를) 넘었습니다.", period,
				formatMoney(m.Value, m.Unit), m.Unit, formatMoney(m.Limit, m.Unit), m.Unit))
	case notifyJobConclusion:
		job, conclusion := strconv.Quote(m.Job), m.Detail
		if names, ok := notifyConclusions[m.Detail]; ok {
			conclusion = pick(names[0], names[1])
		}
		summary = pick(fmt.Sprintf("GitHub reports that job %s (%d) %s.", job, m.JobID, conclusion),
			fmt.Sprintf("GitHub에서 작업 %s(%d)이(가) %s(으)로 끝났습니다.", job, m.JobID, conclusion))
	case notifyAudit:
		actor := cmp.Or(m.Actor, "runquill")
		summary = pick(fmt.Sprintf("%s ran %s", actor, m.Subject), fmt.Sprintf("%s이(가) %s을(를) 실행했습니다", actor, m.Subject))
		if m.Detail != "" {
			summary += pick(" on "+m.Detail+".", ": "+m.Detail)
		} else {
			summary += "."
		}
	case notifyManagerStarted:
		summary = pick("Runquill "+m.Subject+" started.", "Runquill "+m.Subject+"이(가) 시작되었습니다.")
	case notifyRuleTriggered:
		series := m.Subject + ruleScopeSuffix(m.Detail, ko)
		summary = pick(fmt.Sprintf("%s is %s %s, against %s for %s.", series, alertNumber(m.Value), m.Unit, m.Reason, notifyDuration(m.Waiting, locale)),
			fmt.Sprintf("%s 값이 %s %s로, %s 동안 조건 %s을(를) 만족했습니다.", series, alertNumber(m.Value), m.Unit, notifyDuration(m.Waiting, locale), m.Reason))
	case notifyRuleRecovered:
		series := m.Subject + ruleScopeSuffix(m.Detail, ko)
		summary = pick(series+" is back within the rule's threshold.", series+" 값이 다시 규칙의 기준 안에 있습니다.")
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

// notifyScopeLabels names the parts of a scope, in English and Korean.
var notifyScopeLabels = map[string][2]string{
	"host":    {"host", "호스트"},
	"repo":    {"repository", "저장소"},
	"pool":    {"pool", "풀"},
	"image":   {"image", "이미지"},
	"surface": {"authentication on", "인증 대상"},
	"client":  {"client", "클라이언트"},
	"budget":  {"budget", "예산"},
	"rule":    {"rule", "규칙"},
	"series":  {"series", "시계열"},
	"kind":    {"kind", "종류"},
}

// notifyScopeLabel names a scope such as "host:ssh://a" for people. A scope
// of several space-separated parts, such as "host:a image:b", lists them all.
func notifyScopeLabel(scope string, ko bool) string {
	if scope == "" {
		if ko {
			return "매니저 전체"
		}
		return "whole manager"
	}
	parts := strings.Fields(scope)
	for i, part := range parts {
		kind, name, _ := strings.Cut(part, ":")
		if names, ok := notifyScopeLabels[kind]; ok {
			if ko {
				parts[i] = names[1] + " " + name
			} else {
				parts[i] = names[0] + " " + name
			}
		}
	}
	return strings.Join(parts, ", ")
}

// notifyReasonCode replaces the error text an event quotes with a code, as
// API token callers read it. A failed job's reason is Runquill's own sentence,
// and only the last error an expired job quotes is classified.
func notifyReasonCode(kind notifyKind, reason string) string {
	if reason == "" {
		return ""
	}
	if kind == notifyRuleTriggered {
		return reason // the rule's own condition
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

// ruleScopeSuffix names a rule's series scope after the series, such as " (pool gpu)".
func ruleScopeSuffix(scope string, ko bool) string {
	if scope == "" {
		return ""
	}
	if ko {
		return "(" + notifyScopeLabel(scope, true) + ")"
	}
	return " (" + notifyScopeLabel(scope, false) + ")"
}

// alertNumber writes a measured value with at most four decimals.
func alertNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*10000)/10000, 'f', -1, 64)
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
