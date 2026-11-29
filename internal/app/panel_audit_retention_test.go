package app

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAuditRetention(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"":        365 * 24 * time.Hour,
		"  ":      365 * 24 * time.Hour,
		"0":       0,
		"off":     0,
		"90d":     90 * 24 * time.Hour,
		"2160h":   90 * 24 * time.Hour,
		" 30d ":   30 * 24 * time.Hour,
		"1h":      time.Hour,
		"3650d":   3650 * 24 * time.Hour,
		"8760h0m": 365 * 24 * time.Hour,
	} {
		got, err := parseAuditRetention(raw)
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"-1h", "-5d", "30m", "1.5d", "forever", "d", "3651d", "0s"} {
		if _, err := parseAuditRetention(raw); err == nil || !strings.Contains(err.Error(), "RUNQUILL_AUDIT_RETENTION") {
			t.Errorf("%q: accepted or unclear error: %v", raw, err)
		}
	}
}

func TestLoadPanelConfigRejectsInvalidAuditRetention(t *testing.T) {
	t.Setenv("RUNQUILL_PANEL_URL", "http://127.0.0.1:8081")
	t.Setenv("RUNQUILL_PANEL_GITHUB_CLIENT_ID", "client")
	t.Setenv("RUNQUILL_PANEL_GITHUB_CLIENT_SECRET", "secret")
	t.Setenv("RUNQUILL_AUDIT_RETENTION", "")
	cfg, err := loadPanelOAuthConfig()
	if err != nil || cfg.auditRetention != defaultAuditRetention {
		t.Fatalf("default: %v, %v", cfg.auditRetention, err)
	}
	t.Setenv("RUNQUILL_AUDIT_RETENTION", "-30d")
	if _, err := loadPanelOAuthConfig(); err == nil || !strings.Contains(err.Error(), "RUNQUILL_AUDIT_RETENTION") {
		t.Fatalf("negative retention: %v", err)
	}
}

func TestPruneAuditDeletesOnlyEventsOlderThanRetention(t *testing.T) {
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	access := panelAccessForTest(t, q)
	now := time.Unix(1_800_000_000, 0)
	cutoff := now.Add(-30 * 24 * time.Hour).Unix()
	if _, err := q.Exec(`DELETE FROM panel_audit`); err != nil {
		t.Fatal(err)
	}
	// More old rows than one batch, interleaved with rows at and after the cutoff.
	old := 2*panelAuditPruneBatch + 7
	if _, err := q.Exec(`WITH RECURSIVE n(i) AS (VALUES (1) UNION ALL SELECT i + 1 FROM n WHERE i < ?)
        INSERT INTO panel_audit(actor, action, target, occurred_at) SELECT 101, 'old', '', ? - i FROM n`, old, cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Exec(`INSERT INTO panel_audit(actor, action, target, occurred_at) VALUES
        (101, 'kept', 'at cutoff', ?), (101, 'kept', 'recent', ?), (101, 'kept', 'future', ?)`,
		cutoff, now.Unix()-60, now.Unix()+60); err != nil {
		t.Fatal(err)
	}
	count := func(action string) (n int) {
		t.Helper()
		if err := q.QueryRow(`SELECT count(*) FROM panel_audit WHERE action = ?`, action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 0 keeps every event.
	access.cfg.auditRetention = 0
	if err := access.pruneExpired(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if count("old") != old || count("kept") != 3 {
		t.Fatalf("retention 0 deleted events: %d old, %d kept", count("old"), count("kept"))
	}

	access.cfg.auditRetention = 30 * 24 * time.Hour
	pruned, err := access.pruneAudit(t.Context(), now)
	if err != nil || pruned != int64(old) {
		t.Fatalf("pruned %d, %v; want %d", pruned, err, old)
	}
	if count("old") != 0 || count("kept") != 3 {
		t.Fatalf("after pruning: %d old, %d kept", count("old"), count("kept"))
	}
	if err := access.pruneExpired(t.Context(), now); err != nil || count("kept") != 3 {
		t.Fatalf("a second prune: %d kept, %v", count("kept"), err)
	}
}
