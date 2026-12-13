package app

import (
	"bytes"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// host forget runs beside a manager that holds the queue open: it releases the leases on a host
// that left the configuration in reconcile's order, keeps a lease whose runner GitHub reports
// busy, and drops the host's saved slot count once no lease names it.
func TestHostForgetReleasesLeasesOfAnUnconfiguredHost(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	const gone = "ssh://builder@old.example.com"
	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_BACKEND", "docker")
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local")
	q, err := openQueue(path) // the running manager
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if _, err := q.ExecContext(ctx, panelAccessSchema); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	for id, host := range map[int64]string{21: gone, 22: gone, 23: gone, 24: "local"} {
		recordTestJob(t, q, id, "runquill-1-1-ci", now.Add(-time.Hour))
		if _, err := q.ExecContext(ctx, "UPDATE jobs SET runner_name = ?, runner_host = ?, launched_at = ? WHERE job_id = ?",
			fmt.Sprintf("runquill-%d-00000000000a", id), host, now.Add(-time.Hour).Unix(), id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := q.ExecContext(ctx, "INSERT INTO docker_hosts (host, untracked_slots) VALUES (?, 2), ('local', 0)", gone); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var deleted []string
	busy := true
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"stub"}`)
		case "GET /repos/owner/repo/actions/runners":
			name := r.URL.Query().Get("name")
			switch {
			case strings.HasPrefix(name, "runquill-21-"):
				fmt.Fprintf(w, `{"runners":[{"id":210,"name":%q,"status":"offline","busy":false}]}`, name)
			case strings.HasPrefix(name, "runquill-23-"):
				fmt.Fprintf(w, `{"runners":[{"id":230,"name":%q,"status":"online","busy":%t}]}`, name, busy)
			default:
				fmt.Fprint(w, `{"runners":[]}`)
			}
		case "DELETE /repos/owner/repo/actions/runners/210", "DELETE /repos/owner/repo/actions/runners/230":
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		case "GET /repos/owner/repo/actions/jobs/21":
			fmt.Fprint(w, `{"status":"queued"}`)
		case "GET /repos/owner/repo/actions/jobs/22", "GET /repos/owner/repo/actions/jobs/23":
			fmt.Fprint(w, `{"status":"completed","conclusion":"success"}`)
		default:
			t.Errorf("unexpected API request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	loadAPI := func() (*github, error) { return gh, nil }
	lease := func(id int64) (string, string) {
		t.Helper()
		var runner, host string
		if err := q.QueryRowContext(ctx, "SELECT coalesce(runner_name, ''), coalesce(runner_host, '') FROM jobs WHERE job_id = ?", id).Scan(&runner, &host); err != nil {
			t.Fatal(err)
		}
		return runner, host
	}
	audits := func() []string {
		t.Helper()
		rows, err := q.QueryContext(ctx, "SELECT actor || ' ' || action || ' ' || target FROM panel_audit ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out = append(out, line)
		}
		return out
	}

	// A configured host and an unknown one are refused.
	var out bytes.Buffer
	if err := forgetHost(ctx, &out, "local", false, loadAPI, now); err == nil || !strings.Contains(err.Error(), "runner host local is still configured") {
		t.Fatalf("configured host: %v", err)
	}
	if err := forgetHost(ctx, &out, "ssh://typo", false, loadAPI, now); err == nil || !strings.Contains(err.Error(), "unconfigured hosts with state: "+gone) {
		t.Fatalf("unknown host: %v", err)
	}

	// --dry-run changes nothing and deletes no registration.
	out.Reset()
	if err := forgetHost(ctx, &out, gone, true, loadAPI, now); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Would release job 21 runner runquill-21-00000000000a (owner/repo)",
		"Would release job 22",
		"Kept job 23 runner runquill-23-00000000000a (owner/repo): GitHub reports the runner busy",
		"Would keep runner host " + gone + " while 1 leases remain. Nothing was changed.",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run lacks %q:\n%s", want, out.String())
		}
	}
	if runner, _ := lease(21); runner == "" || len(deleted) != 0 || len(audits()) != 0 {
		t.Fatalf("dry run changed state: lease %q, deleted %v, audit %v", runner, deleted, audits())
	}

	// The busy runner keeps its lease and the host its row; the others are released.
	out.Reset()
	err = forgetHost(ctx, &out, gone, false, loadAPI, now)
	if err == nil || !strings.Contains(err.Error(), "1 runner leases remain on "+gone) {
		t.Fatalf("forget with a busy runner: %v\n%s", err, out.String())
	}
	if !slices.Equal(deleted, []string{"/repos/owner/repo/actions/runners/210"}) {
		t.Fatalf("deleted registrations %v", deleted)
	}
	waiting := readJob(t, q, 21)
	if waiting.runnerName != "" || waiting.phase != queued || waiting.retryReason != "runner became unavailable while the job was queued" || waiting.launchFailures != 1 {
		t.Fatalf("queued job after release: %+v", waiting)
	}
	var phase int
	var cleaned, cleanedHost, conclusion string
	if err := q.QueryRowContext(ctx, `SELECT phase, coalesce(runner_cleaned_at, ''), coalesce(runner_cleaned_host, ''), coalesce(conclusion, '')
		FROM jobs WHERE job_id = 22`).Scan(&phase, &cleaned, &cleanedHost, &conclusion); err != nil {
		t.Fatal(err)
	}
	if phase != int(completed) || cleaned == "" || cleanedHost != gone || conclusion != "success" {
		t.Fatalf("finished job: phase %d cleaned %q on %q conclusion %q", phase, cleaned, cleanedHost, conclusion)
	}
	if runner, host := lease(23); runner == "" || host != gone {
		t.Fatal("the busy runner lost its lease")
	}
	if runner, host := lease(24); runner == "" || host != "local" {
		t.Fatal("a lease on a configured host was touched")
	}
	if states, _ := readHostStates(ctx, q.DB); !states[gone].untrackedSlots.Valid {
		t.Fatal("the host row went while a lease remains")
	}
	if got := audits(); !slices.Equal(got, []string{"0 host.forget " + gone + ": 2 runner leases released, 1 kept"}) {
		t.Fatalf("audit %q", got)
	}

	// Once its job ends the last lease goes, then the host row.
	mu.Lock()
	busy = false
	mu.Unlock()
	out.Reset()
	if err := forgetHost(ctx, &out, gone, false, loadAPI, now); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Forgot runner host "+gone+": 1 runner leases, 2 untracked slots.") {
		t.Fatalf("output:\n%s", out.String())
	}
	if runner, _ := lease(23); runner != "" {
		t.Fatal("the last lease was kept")
	}
	if states, _ := readHostStates(ctx, q.DB); len(states) != 1 {
		t.Fatalf("host states after forget: %v", states)
	}
	if got := audits(); len(got) != 2 || got[1] != "0 host.forget "+gone+": 1 runner leases, 2 untracked slots" {
		t.Fatalf("audit %q", got)
	}
	if err := forgetHost(ctx, &out, gone, false, loadAPI, now); err == nil || !strings.Contains(err.Error(), "the queue holds nothing for runner host "+gone) {
		t.Fatalf("second forget: %v", err)
	}
}

// A host with only a saved slot count needs no GitHub call, and doctor points at the command.
func TestHostForgetDropsSlotsAndDoctorWarns(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	const gone = "ssh://builder@old.example.com"
	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_BACKEND", "docker")
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local")
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if _, err := q.ExecContext(ctx, "INSERT INTO docker_hosts (host, untracked_slots, cordoned) VALUES (?, 3, 1), ('ssh://idle', 0, 0)", gone); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	checkStrayHosts(ctx, func(name string, err error) { t.Errorf("%s: %v", name, err) }, func(name string) { warnings = append(warnings, name) })
	want := "runner host " + gone + " is not configured but holds 0 runner leases and 3 untracked slots that count toward the runner limit; once it is gone for good, run: runquill host forget " + gone
	if !slices.Equal(warnings, []string{want}) {
		t.Fatalf("doctor warnings %q", warnings)
	}
	var out bytes.Buffer
	noGitHub := func() (*github, error) { t.Fatal("GitHub was loaded"); return nil, nil }
	if err := forgetHost(ctx, &out, gone, false, noGitHub, time.Now()); err != nil {
		t.Fatal(err)
	}
	if states, _ := readHostStates(ctx, q.DB); len(states) != 1 {
		t.Fatalf("host states after forget: %v", states)
	}
	warnings = nil
	checkStrayHosts(ctx, func(name string, err error) { t.Errorf("%s: %v", name, err) }, func(name string) { warnings = append(warnings, name) })
	if len(warnings) != 0 {
		t.Fatalf("doctor still warns: %q", warnings)
	}
}

func TestHostForgetCommandArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}, {"--force", "x"}, {""}} {
		var stdout, stderr bytes.Buffer
		if code := hostForgetCommand(t.Context(), args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "Usage: runquill host forget") {
			t.Errorf("%q: code %d, stderr %q", args, code, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := hostForgetCommand(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "--dry-run") {
		t.Fatalf("--help: code %d, %q", code, stdout.String())
	}
}
