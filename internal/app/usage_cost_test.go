package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rate(value float64) *float64 { return &value }

func TestUsageCostNormalize(t *testing.T) {
	for _, c := range []struct {
		name string
		in   *usageCost
		want *usageCost
		err  error
	}{
		{"nil", nil, nil, nil},
		{"no rates turns costs off", &usageCost{Currency: "usd"}, nil, nil},
		{"empty pools are dropped", &usageCost{Currency: "eur", Pools: map[string]usagePoolCost{"gpu": {}}}, nil, nil},
		{"currency is upper-cased", &usageCost{Currency: " krw ", RunnerHour: rate(0)},
			&usageCost{Currency: "KRW", RunnerHour: rate(0)}, nil},
		{"missing currency", &usageCost{RunnerHour: rate(1)}, nil, errUsageCostCurrency},
		{"long currency", &usageCost{Currency: "USDT", GitHubMinute: rate(1)}, nil, errUsageCostCurrency},
		{"negative rate", &usageCost{Currency: "USD", RunnerHour: rate(-1)}, nil, errUsageCostRate},
		{"huge pool rate", &usageCost{Currency: "USD", Pools: map[string]usagePoolCost{"gpu": {GitHubMinute: rate(2e6)}}}, nil, errUsageCostRate},
		{"bad pool name", &usageCost{Currency: "USD", Pools: map[string]usagePoolCost{"GPU": {RunnerHour: rate(1)}}}, nil, errUsageCostPools},
	} {
		got, err := c.in.normalize()
		if !errors.Is(err, c.err) {
			t.Errorf("%s: error %v, want %v", c.name, err, c.err)
			continue
		}
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(c.want)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("%s: %s, want %s", c.name, gotJSON, wantJSON)
		}
	}
	many := &usageCost{Currency: "USD", Pools: map[string]usagePoolCost{}}
	for i := range usageCostMaxPools + 1 {
		many.Pools[strings.Repeat("p", 1+i%30)+string(rune('a'+i/30))] = usagePoolCost{RunnerHour: rate(1)}
	}
	if _, err := many.normalize(); !errors.Is(err, errUsageCostPools) {
		t.Fatalf("%d pools: %v", len(many.Pools), err)
	}
}

func TestParseUsageCostEnv(t *testing.T) {
	cost, err := parseUsageCostEnv(`{"currency":"usd","runner_hour":0.05,"pools":{"gpu":{"runner_hour":1.2}}}`)
	if err != nil || cost.Currency != "USD" || *cost.RunnerHour != 0.05 || *cost.Pools["gpu"].RunnerHour != 1.2 {
		t.Fatalf("cost %+v: %v", cost, err)
	}
	if cost, err := parseUsageCostEnv(" "); cost != nil || err != nil {
		t.Fatalf("empty = %+v, %v", cost, err)
	}
	for _, raw := range []string{`{"currency":"USD","runner_hour":1,"hourly":2}`, `{"currency":"USD"} {}`, `[1]`, `{"runner_hour":1}`} {
		if _, err := parseUsageCostEnv(raw); err == nil || !strings.Contains(err.Error(), usageCostEnv) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestUsageCostAmounts(t *testing.T) {
	q := openUsageQueue(t, filepath.Join(t.TempDir(), "queue.sqlite3"))
	t.Cleanup(q.close)
	pools := workerPools{"default": {}, "gpu": {Hosts: []string{"g1"}}, "arm": {Hosts: []string{"a1"}}}
	// Yesterday: a 30-second job, which GitHub bills as one minute, and an hour on gpu.
	insertUsageJob(t, q, usageFinishedJob(1, "owner/app", "h1", usageNow.Add(-24*time.Hour), time.Minute, 30*time.Second))
	gpu := usageFinishedJob(2, "owner/ml", "g1", usageNow.Add(-24*time.Hour), time.Minute, time.Hour)
	gpu.route = "runquill-1-1-pool__gpu__train"
	insertUsageJob(t, q, gpu)
	if err := rollupUsage(t.Context(), q, pools, usageNow); err != nil {
		t.Fatal(err)
	}
	// Two days ago, rolled up before github_minutes existed: 90 seconds count as 1.5 minutes.
	twoDaysAgo := usageNow.AddDate(0, 0, -2).Format(time.DateOnly)
	if _, err := q.Exec(`INSERT INTO usage_daily (day, repository, pool, host, jobs, runner_seconds) VALUES (?, 'owner/app', 'default', 'h1', 1, 90)`,
		twoDaysAgo); err != nil {
		t.Fatal(err)
	}
	// Today, not rolled up: half an hour on arm, which has no rate.
	arm := usageFinishedJob(3, "owner/app", "a1", usageNow.Add(-time.Hour), time.Minute, 30*time.Minute)
	arm.route = "runquill-1-1-pool__arm__build"
	insertUsageJob(t, q, arm)

	// No default runner-hour rate, so arm has none; the GitHub rate covers every pool.
	cost := &usageCost{Currency: "USD", GitHubMinute: rate(0.01),
		Pools: map[string]usagePoolCost{"default": {RunnerHour: rate(0.6)}, "gpu": {RunnerHour: rate(3)}}}
	u, err := parseUsageQuery(map[string][]string{"group": {"pool"}, "from": {twoDaysAgo}}, usageNow)
	if err != nil {
		t.Fatal(err)
	}
	report, err := readUsage(t.Context(), q.DB, u, pools, cost)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]usageTotals{}
	for _, group := range report.Series {
		byKey[group.Key] = group.usageTotals
	}
	amount := func(value *float64) float64 {
		if value == nil {
			return -1
		}
		return *value
	}
	// default: (30 + 90) s at 0.6/h = 0.02; GitHub 1 + 1.5 minutes at 0.01 = 0.025.
	if d := byKey["default"]; amount(d.Cost) != 0.02 || amount(d.GitHubCost) != 0.025 || amount(d.Savings) != 0.005 || d.CostPartial {
		t.Errorf("default = %+v", d)
	}
	// gpu: one hour at 3; GitHub 60 minutes at the default 0.01.
	if g := byKey["gpu"]; amount(g.Cost) != 3 || amount(g.GitHubCost) != 0.6 || amount(g.Savings) != -2.4 {
		t.Errorf("gpu = %+v", g)
	}
	// arm has no runner-hour rate: its cost is unknown, its GitHub estimate is not.
	if a := byKey["arm"]; a.Cost != nil || !a.CostPartial || amount(a.GitHubCost) != 0.3 || a.Savings != nil {
		t.Errorf("arm = %+v", a)
	}
	if tot := report.Totals; amount(tot.Cost) != 3.02 || !tot.CostPartial || amount(tot.GitHubCost) != 0.925 || tot.GitHubCostPartial || tot.Savings != nil {
		t.Errorf("totals = %+v", tot)
	}
	if report.CostRates != cost {
		t.Error("the report does not carry its rates")
	}

	// Without rates nothing about cost is encoded.
	plain, err := readUsage(t.Context(), q.DB, u, pools, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(plain)
	if strings.Contains(string(data), "cost") || strings.Contains(string(data), "savings") {
		t.Fatalf("unpriced usage = %s", data)
	}
	// A rate of one kind leaves the other absent; a rate of 0 is free, not unset.
	free := &usageCost{Currency: "EUR", RunnerHour: rate(0)}
	report, _ = readUsage(t.Context(), q.DB, u, pools, free)
	if tot := report.Totals; amount(tot.Cost) != 0 || tot.GitHubCost != nil || tot.Savings != nil || tot.CostPartial {
		t.Errorf("free totals = %+v", tot)
	}
	summary, err := usageSummary(t.Context(), q, usageNow, 7*24*time.Hour, pools, cost)
	if err != nil {
		t.Fatal(err)
	}
	// The raw jobs: 30 s default, 1 h gpu and 30 min arm.
	if amount(summary.Cost) != 3.005 || !summary.CostPartial || amount(summary.GitHubCost) != 0.91 {
		t.Errorf("summary = %+v", summary)
	}
}

func TestUsageCostIsSavedWithOperationSettings(t *testing.T) {
	ctx := t.Context()
	t.Setenv("RUNQUILL_BACKEND", "docker")
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local")
	t.Setenv("RUNQUILL_DOCKER_HOST_LIMITS", "")
	t.Setenv("RUNQUILL_WORKER_POOLS", "")
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer q.close()
	deployment := &usageCost{Currency: "USD", RunnerHour: rate(0.1)}
	cfg := config{limit: 2, pollInterval: 30 * time.Second, runnerImage: "runquill-runner:local", usageCost: deployment}
	base, err := configureRunnerRuntime(cfg.runnerImage)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := loadOperations(ctx, q.DB, cfg, base)
	if err != nil {
		t.Fatal(err)
	}
	panel := newPanel(cfg)
	panel.operations, panel.backend = ops, base.kind
	if panel.usageCost() != deployment {
		t.Fatal("RUNQUILL_USAGE_COST is not the default")
	}
	access := panelAccessForTest(t, q)
	if _, err := q.Exec("INSERT INTO panel_users(github_id, role) VALUES (102, 'operator')"); err != nil {
		t.Fatal(err)
	}
	login := func(id int64) string {
		t.Helper()
		key, err := access.startSession(ctx, panelIdentity{GitHubID: id, Login: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	admin, operator := login(101), login(102)
	handler := panelHandler(panel, access, true)
	send := func(method, path, session, body string, expected int) string {
		t.Helper()
		req := httptest.NewRequest(method, access.cfg.origin+path, bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", access.cfg.origin)
		req.AddCookie(&http.Cookie{Name: access.cookieName("session"), Value: session})
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != expected {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, res.Code, expected, res.Body)
		}
		return res.Body.String()
	}
	body := `{"currency":"krw","runner_hour":120,"github_minute":11,"pools":{"gpu":{"runner_hour":3000},"arm":{}}}`
	send("PUT", "/api/usage/cost", operator, body, http.StatusForbidden)
	send("PUT", "/api/usage/cost", admin, `{"currency":"KRW","runner_hour":-1}`, http.StatusBadRequest)
	send("PUT", "/api/usage/cost", admin, `{"currency":"KRW","hourly":1}`, http.StatusBadRequest)
	saved := send("PUT", "/api/usage/cost", admin, body, http.StatusOK)
	if saved != `{"cost":{"currency":"KRW","runner_hour":120,"github_minute":11,"pools":{"gpu":{"runner_hour":3000}}}}`+"\n" {
		t.Fatalf("saved = %s", saved)
	}
	state := ops.current.Load()
	if state.policy.Revision != 1 || panel.usageCost().Currency != "KRW" {
		t.Fatalf("rates were not applied: %+v", state.policy)
	}
	// The settings form neither sends nor clears the rates.
	policy := state.policy
	policy.UsageCost = nil
	policy.Limit = 3
	data, _ := json.Marshal(policy)
	send("PUT", "/api/settings", admin, string(data), http.StatusOK)
	if cost := panel.usageCost(); cost == nil || cost.Currency != "KRW" || ops.current.Load().policy.Limit != 3 {
		t.Fatalf("PUT /api/settings changed the rates: %+v", cost)
	}
	restarted, err := loadOperations(ctx, q.DB, cfg, base)
	if err != nil {
		t.Fatal(err)
	}
	if cost := restarted.current.Load().policy.UsageCost; cost == nil || *cost.RunnerHour != 120 || *cost.Pools["gpu"].RunnerHour != 3000 {
		t.Fatalf("restart lost the rates: %+v", cost)
	}
	// null turns costs off, even though RUNQUILL_USAGE_COST sets them.
	if got := send("PUT", "/api/usage/cost", admin, "null", http.StatusOK); got != `{"cost":null}`+"\n" {
		t.Fatalf("cleared = %s", got)
	}
	restarted, err = loadOperations(ctx, q.DB, cfg, base)
	if err != nil {
		t.Fatal(err)
	}
	if cost := restarted.current.Load().policy.UsageCost; cost != nil {
		t.Fatalf("a saved null did not override the deployment: %+v", cost)
	}
	// Setting the deployment's own rates again stores no override.
	send("PUT", "/api/usage/cost", admin, `{"currency":"USD","runner_hour":0.1}`, http.StatusOK)
	var stored string
	if err := q.QueryRow("SELECT policy FROM operation_settings WHERE id = 1").Scan(&stored); err != nil || strings.Contains(stored, "usage_cost") {
		t.Fatalf("stored %s: %v", stored, err)
	}
	var audits int
	var target string
	if err := q.QueryRow(`SELECT count(*), max(target) FROM panel_audit WHERE action = 'usage_cost.update' AND actor = 101`).Scan(&audits, &target); err != nil || audits != 3 {
		t.Fatalf("audits %d: %v", audits, err)
	}
	if !strings.Contains(target, "->") {
		t.Fatalf("audit target %q", target)
	}
}

func TestFormatMoney(t *testing.T) {
	for _, c := range []struct {
		amount   float64
		currency string
		want     string
	}{{12.346, "USD", "12.35"}, {1234.6, "KRW", "1235"}, {0.0004, "EUR", "0.00"}, {-0.001, "EUR", "0.00"}, {1.2344, "KWD", "1.234"}, {-2.4, "USD", "-2.40"}} {
		if got := formatMoney(c.amount, c.currency); got != c.want {
			t.Errorf("formatMoney(%v, %s) = %s, want %s", c.amount, c.currency, got, c.want)
		}
	}
}
