package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestClassifyErrorNeverEchoesInput(t *testing.T) {
	for text, want := range map[string]string{
		"": "",
		"dial tcp 10.0.0.7:22: connection refused":      "host_unreachable",
		"ssh: handshake failed: unable to authenticate": "auth_failed",
		"context deadline exceeded":                     "timeout",
		"GitHub API returned HTTP 502":                  "github_api",
		"open /var/lib/runquill/x: no space left":       "unknown",
	} {
		if got := classifyError(text); got != want {
			t.Errorf("classifyError(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestTokensAndMCPReadErrorCodesNotRawText(t *testing.T) {
	const marker = "build-7.corp.internal"
	f := newPanelFixture(t)
	panel := newPanel(config{})
	f.handler = panelHandler(panel, f.access, true)
	ctx := t.Context()
	now := time.Now()
	for id, update := range map[int64]string{
		2: "phase = 2, failure = 'not started within 24 hours; last error: provision runner: " + marker + " timed out'",
		3: "retry_reason = 'provision runner: dial tcp " + marker + ":22: connection refused'",
	} {
		j := job{id: id, repository: "owner/app", route: fmt.Sprintf("runquill-90%d-1-build", id), discoverySource: "webhook"}
		if _, err := f.q.record(ctx, j, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.q.ExecContext(ctx, "UPDATE jobs SET "+update+" WHERE job_id = ?", id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.q.ExecContext(ctx, "UPDATE jobs SET retry_at = ? WHERE job_id = 3", now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	hosts := []hostCapacity{
		{dockerHostSnapshot: dockerHostSnapshot{Name: "ssh://w2", Err: errors.New("ssh: connect to " + marker + ": permission denied (/home/ops/.ssh/id)")}, Limit: 3},
	}
	panel.capture(ctx, f.q, hosts, 0, 5, nil, nil)
	token := mcpToken(t, f.q, 102, "fleet:read")

	for _, path := range []string{"/snapshot", "/api/jobs", "/api/jobs/2", "/api/jobs/3"} {
		rec := f.call(http.MethodGet, path, "", token, false)
		f.expect(rec, http.StatusOK)
		if strings.Contains(rec.Body.String(), marker) {
			t.Fatalf("%s leaked raw error text to an API token: %s", path, rec.Body)
		}
	}
	rec := f.call(http.MethodGet, "/snapshot", "", token, false)
	if body := rec.Body.String(); !strings.Contains(body, `"error":"auth_failed"`) || !strings.Contains(body, `"retry_reason":"host_unreachable"`) {
		t.Fatalf("snapshot lacks error codes: %s", body)
	}
	if body := f.call(http.MethodGet, "/api/jobs/2", "", token, false).Body.String(); !strings.Contains(body, "last error: timeout") {
		t.Fatalf("expired job failure was not classified: %s", body)
	}
	if data, err := panelSnapshotSource(panel, true)(); err != nil || strings.Contains(string(data), marker) {
		t.Fatalf("token event stream leaked raw error text: %s %v", data, err)
	}

	m := &mcpFixture{panelFixture: f, panel: panel, read: token}
	for _, call := range []struct {
		tool string
		args any
	}{{"fleet_status", nil}, {"list_hosts", nil}, {"list_jobs", map[string]any{}}, {"get_job", map[string]any{"id": 2}}, {"get_job", map[string]any{"id": 3}}} {
		if text := m.tool(call.tool, call.args).Content[0].Text; strings.Contains(text, marker) {
			t.Fatalf("MCP %s leaked raw error text: %s", call.tool, text)
		}
	}

	// Sessions keep the text, and classifying for tokens did not rewrite the shared snapshot.
	for _, path := range []string{"/snapshot", "/api/jobs", "/api/jobs/3"} {
		rec := f.call(http.MethodGet, path, "", "admin", false)
		f.expect(rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), marker) {
			t.Fatalf("%s hid the raw error from an administrator: %s", path, rec.Body)
		}
	}
}
