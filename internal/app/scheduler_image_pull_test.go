package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	core "k8s.io/api/core/v1"
)

func TestKubernetesReportsImagePullInProgress(t *testing.T) {
	ready := []core.PodCondition{{Type: core.PodReadyToStartContainers, Status: core.ConditionTrue}}
	waiting := func(reason string) core.ContainerState {
		return core.ContainerState{Waiting: &core.ContainerStateWaiting{Reason: reason}}
	}
	for _, tc := range []struct {
		name         string
		init, runner core.ContainerState
		conditions   []core.PodCondition
		want         string
	}{
		{"init container pulls", waiting("PodInitializing"), waiting("PodInitializing"), ready, kubeImagePulling},
		{"runner container pulls", core.ContainerState{Terminated: &core.ContainerStateTerminated{}}, waiting("ContainerCreating"), ready, kubeImagePulling},
		{"init container runs", core.ContainerState{Running: &core.ContainerStateRunning{}}, waiting("PodInitializing"), ready, "pod_initializing"},
		{"pull failed", waiting("ImagePullBackOff"), waiting("PodInitializing"), ready, "pod_image_pull"},
		{"sandbox not ready", waiting("PodInitializing"), waiting("PodInitializing"), nil, "pod_preparing"},
	} {
		pod := core.Pod{Spec: core.PodSpec{NodeName: "fixture-node"}, Status: core.PodStatus{
			Phase: core.PodPending, Conditions: tc.conditions,
			InitContainerStatuses: []core.ContainerStatus{{Name: "prepare-jit", State: tc.init}},
			ContainerStatuses:     []core.ContainerStatus{{Name: "runner", State: tc.runner}},
		}}
		if got := kubePodDiagnostic(pod).Code; got != tc.want {
			t.Errorf("%s: diagnostic %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A first image pull on a node can outlast idleTimeout before the runner registers, so a Pod still
// pulling keeps its lease until imagePullGrace, while a failed pull is cleaned up as before.
func TestSchedulerSparesKubernetesRunnerPullingItsImage(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	pulling := jobDiagnostic{kubeImagePulling, "Kubernetes is pulling the runner image."}
	pullFailed := jobDiagnostic{"pod_image_pull", "Kubernetes could not pull the runner image."}
	for _, tt := range []struct {
		name string
		// launched is how long before the reconcile the runner started; bumped is when its idle timer last restarted.
		launched, bumped time.Duration
		detail           jobDiagnostic
		removed          bool
		reason           string
	}{
		{"still pulling after the idle timeout", 6 * time.Minute, 6 * time.Minute, pulling, false, ""},
		{"pull failed", 6 * time.Minute, 6 * time.Minute, pullFailed, true, "Previous runner · Kubernetes could not pull the runner image."},
		{"pull grace ended", imagePullGrace + time.Second, 10 * time.Second, pulling, true,
			fmt.Sprintf("Previous runner · Kubernetes was still pulling the runner image %d minutes after the launch.", int(imagePullGrace.Minutes()))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			now := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now.Add(-time.Hour))
			if _, err := q.ExecContext(t.Context(), `UPDATE jobs SET changed_at = ?, runner_name = ?, runner_host = ?,
				runner_id = 55, launched_at = ?, runner_launch_ms = ? WHERE job_id = ?`, now.Add(-time.Hour).Unix(), runner, kubeHost,
				now.Add(-tt.bumped).Unix(), now.Add(-tt.launched).UnixMilli(), j.id); err != nil {
				t.Fatal(err)
			}
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if !tt.removed {
					t.Errorf("a runner pulling its image must not be checked on GitHub: %s %s", r.Method, r.URL.Path)
				}
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprint(w, `{"token":"stub"}`)
				case "GET /repos/owner/repo/actions/jobs/9":
					fmt.Fprint(w, `{"status":"queued"}`)
				case "GET /repos/owner/repo/actions/runners":
					fmt.Fprint(w, `{"runners":[]}`)
				case "DELETE /repos/owner/repo/actions/runners/55":
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: kubeHost, Containers: map[string]string{runner: "pending"}}}}
			s := &scheduler{queue: q, github: gh, runtime: runtime}
			removed, err := s.reconcile(t.Context(), readJob(t, q, j.id), "pending", tt.detail, now)
			if err != nil {
				t.Fatal(err)
			}
			got := readJob(t, q, j.id)
			if removed != tt.removed || (len(runtime.removed) > 0) != tt.removed {
				t.Fatalf("removed %v (runtime %v), want %v", removed, runtime.removed, tt.removed)
			}
			if !tt.removed {
				if got.runnerName != runner || got.launchedAt != now.Unix() {
					t.Fatalf("pulling runner lost its lease or kept its idle timer: %+v", got)
				}
				// Once the pull ends, the runner still has idleTimeout to register and take the job.
				later := now.Add(idleTimeout - time.Second)
				if removed, err := s.reconcile(t.Context(), got, "running", jobDiagnostic{}, later); err != nil || removed {
					t.Fatalf("runner removed right after its pull: %v, %v", removed, err)
				}
				return
			}
			if got.runnerName != "" || got.phase != queued || got.launchFailures != 1 || !strings.HasPrefix(got.retryReason, tt.reason) {
				t.Fatalf("job after the runner was removed: %+v", got)
			}
		})
	}
}

// A job whose runner keeps being removed before it takes the job opens launch_failing, although each
// attempt waits idleTimeout or longer and its relaunches start fine.
func TestSchedulerReportsRepeatedlyReleasedRunners(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	n, db, _ := alertTestNotifier(t)
	q := testQueue(t)
	now := time.Unix(1_800_000_000, 0)
	j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"stub"}`)
		case "GET /repos/owner/repo/actions/jobs/9":
			fmt.Fprint(w, `{"status":"queued"}`)
		case "GET /repos/owner/repo/actions/runners":
			fmt.Fprint(w, `{"runners":[]}`)
		default:
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	alerts := &fleetAlerts{notifier: n}
	for attempt := range 3 {
		now = now.Add(20 * time.Minute)
		launched := now.Add(-6 * time.Minute)
		if _, err := q.ExecContext(t.Context(), `UPDATE jobs SET runner_name = ?, runner_host = ?, launched_at = ?,
			runner_launch_ms = ? WHERE job_id = ?`, runner, kubeHost, launched.Unix(), launched.UnixMilli(), j.id); err != nil {
			t.Fatal(err)
		}
		alerts.started(j.id, kubeHost, "", launched)
		if got := incidentStates(t, db); attempt > 0 && got != "" {
			t.Fatalf("attempt %d: the job's relaunch changed incidents: %q", attempt+1, got)
		}
		runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: kubeHost, Containers: map[string]string{runner: "pending"}}}}
		s := &scheduler{queue: q, github: gh, runtime: runtime, alerts: alerts}
		if _, err := s.reconcile(t.Context(), readJob(t, q, j.id), "pending",
			jobDiagnostic{"pod_image_pull", "Kubernetes could not pull the runner image."}, now); err != nil {
			t.Fatal(err)
		}
	}
	if got := incidentStates(t, db); got != "launch_failing host:kubernetes open" {
		t.Fatalf("incidents after three released runners: %q", got)
	}
	if detail := listIncidents(t, db)[0].Detail; !strings.Contains(detail.Reason, "could not pull the runner image") {
		t.Fatalf("incident detail %+v", detail)
	}
	alerts.started(10, kubeHost, "", now)
	if got := incidentStates(t, db); got != "launch_failing host:kubernetes resolved" {
		t.Fatalf("incidents after another job started: %q", got)
	}
}
