package app

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
)

func experimentalEnv(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestExperimentalFeaturesFollowTheirSettings(t *testing.T) {
	for _, test := range []struct {
		env     map[string]string
		manager bool
		want    []string
	}{
		{nil, true, nil},
		{map[string]string{"RUNQUILL_ELASTIC": "observe", "RUNQUILL_CONTAINER_ENGINE": "docker"}, true, nil},
		{map[string]string{"RUNQUILL_ELASTIC": " apply "}, true, []string{"RUNQUILL_ELASTIC=apply"}},
		// Only the manager runs the elastic loop.
		{map[string]string{"RUNQUILL_ELASTIC": "apply"}, false, nil},
		{map[string]string{"RUNQUILL_CONTAINER_ENGINE": "podman"}, false, []string{"RUNQUILL_CONTAINER_ENGINE=podman"}},
		{map[string]string{"RUNQUILL_ELASTIC": "apply", "RUNQUILL_CONTAINER_ENGINE": "podman"}, true,
			[]string{"RUNQUILL_ELASTIC=apply", "RUNQUILL_CONTAINER_ENGINE=podman"}},
	} {
		var got []string
		for _, feature := range experimentalFeatures(experimentalEnv(test.env), test.manager) {
			got = append(got, feature.Setting)
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%v (manager %t): got %v, want %v", test.env, test.manager, got, test.want)
		}
	}
}

func TestExperimentalFeaturesWarnOncePerProcess(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var logged sync.Map
	getenv := experimentalEnv(map[string]string{"RUNQUILL_ELASTIC": "apply", "RUNQUILL_CONTAINER_ENGINE": "podman"})
	for range 3 {
		logExperimental(logger, &logged, getenv, true)
	}
	logExperimental(logger, &logged, getenv, false)
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d warnings, want one per feature:\n%s", len(lines), logs.String())
	}
	for i, setting := range []string{"RUNQUILL_ELASTIC=apply", "RUNQUILL_CONTAINER_ENGINE=podman"} {
		if !strings.Contains(lines[i], "level=WARN") || !strings.Contains(lines[i], `setting="`+setting+`"`) ||
			!strings.Contains(lines[i], "not been verified in a real environment") {
			t.Errorf("warning %d: %s", i, lines[i])
		}
	}
}

func TestDoctorWarnsAboutExperimentalSettings(t *testing.T) {
	var warnings []string
	warn := func(line string) { warnings = append(warnings, line) }
	checkExperimentalSettings(experimentalEnv(map[string]string{"RUNQUILL_ELASTIC": "observe"}), warn)
	if len(warnings) != 0 {
		t.Fatalf("observe mode warned: %v", warnings)
	}
	checkExperimentalSettings(experimentalEnv(map[string]string{"RUNQUILL_ELASTIC": "apply", "RUNQUILL_CONTAINER_ENGINE": "podman"}), warn)
	want := []string{
		"elastic limit apply mode (RUNQUILL_ELASTIC=apply) is experimental and not verified in a real environment",
		"Podman container engine (RUNQUILL_CONTAINER_ENGINE=podman) is experimental and not verified in a real environment",
	}
	if !slices.Equal(warnings, want) {
		t.Fatalf("got %q, want %q", warnings, want)
	}
}
