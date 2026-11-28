package app

import (
	"slices"
	"strings"
)

// API tokens and MCP tools read error codes instead of raw host, retry and
// GitHub error text, which can name hosts, paths and engine output. Panel
// sessions keep the text.

// errorCodes are what classifyError returns; a code passes through unchanged,
// so text classified once (such as a live diagnostic) stays the same.
var errorCodes = []string{"host_unreachable", "auth_failed", "timeout", "github_api", "unknown",
	"runner_image_pending", "runner_image_rejected", "waiting_for_github_queue"}

// classifyError maps raw error text to one of errorCodes. Apart from a code
// it is given, it never returns any of its input.
func classifyError(text string) string {
	switch {
	case text == "" || slices.Contains(errorCodes, text):
		return text
	// Runquill's own waiting reasons, as retryDiagnostic sorts them.
	case strings.HasPrefix(text, imageWaitPrefix):
		return "runner_image_pending"
	case strings.HasPrefix(text, "select runner image: "):
		return "runner_image_rejected"
	case strings.HasPrefix(text, "provision runner: waiting for GitHub to queue job"):
		return "waiting_for_github_queue"
	}
	t := strings.ToLower(text)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(t, word) })
	}
	switch {
	case has("timeout", "timed out", "deadline exceeded"):
		return "timeout"
	case has("unauthorized", "permission denied", "authenticate", "forbidden", "bad credentials", "access denied"):
		return "auth_failed"
	case has("github"):
		return "github_api"
	case has("connection refused", "connection reset", "no such host", "unreachable", "cannot connect", "could not connect",
		"dial ", "eof", "ssh:", "offline", "did not answer", "no route to host"):
		return "host_unreachable"
	default:
		return "unknown"
	}
}

// Diagnostics with these codes carry a raw retry or validation error as their message.
var rawDiagnosticCodes = map[string]bool{
	"retry_scheduled": true, "runner_image_pending": true, "runner_image_rejected": true,
	"waiting_for_github_queue": true, "pool_rejected": true,
}

func classifiedDiagnostic(d *jobDiagnostic) *jobDiagnostic {
	if d == nil || !rawDiagnosticCodes[d.Code] {
		return d
	}
	// A new value: the original may be shared with the panel snapshot.
	return &jobDiagnostic{Code: d.Code, Message: classifyError(d.Message)}
}

// classifiedSnapshot copies s with error text replaced by codes. The shared
// snapshot that panel sessions read stays unchanged.
func classifiedSnapshot(s panelSnapshot) panelSnapshot {
	if s.Fleet == nil {
		return s
	}
	fleet := *s.Fleet
	fleet.DockerError = classifyError(fleet.DockerError)
	fleet.Hosts = slices.Clone(fleet.Hosts)
	for i := range fleet.Hosts {
		fleet.Hosts[i].Error = classifyError(fleet.Hosts[i].Error)
	}
	fleet.Jobs = slices.Clone(fleet.Jobs)
	for i := range fleet.Jobs {
		j := &fleet.Jobs[i]
		j.RetryReason, j.PoolError, j.Diagnostic = classifyError(j.RetryReason), classifyError(j.PoolError), classifiedDiagnostic(j.Diagnostic)
	}
	s.Fleet = &fleet
	return s
}

const failureLastError = "; last error: "

func (page *panelHistoryPageResponse) classify() {
	for i := range page.Jobs {
		classifyJob(&page.Jobs[i])
	}
}

// classifyJob replaces the error text of one job history row in place.
func classifyJob(row *panelHistoryJob) {
	row.RetryReason, row.Diagnostic = classifyError(row.RetryReason), classifiedDiagnostic(row.Diagnostic)
	// Other failure reasons are Runquill's own sentences; only an expired job quotes its last error.
	if head, last, ok := strings.Cut(row.Failure, failureLastError); ok {
		row.Failure = head + failureLastError + classifyError(last)
	}
}
