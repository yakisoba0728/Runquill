package app

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetHostCordonWithManagerRunning(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	const host = "ssh://builder@worker.example.com"
	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local,"+host)
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if _, err := q.ExecContext(ctx, `INSERT INTO docker_hosts (host, untracked_slots) VALUES (?, 2)`, host); err != nil {
		t.Fatal(err)
	}
	for _, cordoned := range []bool{true, true, false} {
		var out bytes.Buffer
		if err := setHostCordon(ctx, &out, host, cordoned); err != nil {
			t.Fatal(err)
		}
		states, err := readHostStates(ctx, q.DB)
		state := states[host]
		if err != nil || state.cordoned != cordoned || !state.untrackedSlots.Valid || state.untrackedSlots.Int64 != 2 {
			t.Fatalf("host state after %q: %+v, err=%v", out.String(), state, err)
		}
	}
}

func TestSetHostCordonRejectsUnknownHostAndMissingQueue(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "missing.sqlite3")
	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local")
	if err := setHostCordon(ctx, io.Discard, "local", true); err == nil || !strings.Contains(err.Error(), "start the manager to initialize the queue") {
		t.Fatalf("expected missing queue error, got %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no database creation, stat returned %v", err)
	}
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if err := setHostCordon(ctx, io.Discard, "ssh://worker", true); err == nil || !strings.Contains(err.Error(), "unknown Docker host") {
		t.Fatalf("expected unknown host error, got %v", err)
	}
}

// Hosts added in panel Settings are not in RUNQUILL_DOCKER_HOSTS, but status, the panel and
// the remote CLI list them, so the local command must accept them too.
func TestSetHostCordonAcceptsHostSavedInSettings(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	const saved = "ssh://builder@saved.example.com"
	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local")
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if _, err := q.ExecContext(ctx, `INSERT INTO operation_settings VALUES (1, 1, ?)`,
		`{"docker_hosts":["local","`+saved+`"]}`); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := setHostCordon(ctx, &out, saved, true); err != nil {
		t.Fatal(err)
	}
	states, err := readHostStates(ctx, q.DB)
	if err != nil || !states[saved].cordoned || out.String() != "Docker host "+saved+" cordoned.\n" {
		t.Fatalf("host state %+v, output %q, err=%v", states[saved], out.String(), err)
	}
	if err := setHostCordon(ctx, io.Discard, "ssh://builder@other.example.com", true); err == nil || !strings.Contains(err.Error(), "unknown Docker host") {
		t.Fatalf("expected unknown host error, got %v", err)
	}
}

// Only a missing or uninitialized queue gets the hint to start the manager.
func TestSetHostCordonKeepsSettingsErrors(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local")
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if _, err := q.ExecContext(ctx, `INSERT INTO operation_settings VALUES (1, 1, '[]')`); err != nil {
		t.Fatal(err)
	}
	err = setHostCordon(ctx, io.Discard, "local", true)
	if err == nil || !strings.Contains(err.Error(), "saved operation settings are invalid") || strings.Contains(err.Error(), "start the manager") {
		t.Fatalf("expected the settings error alone, got %v", err)
	}
}

// A host removed from Settings can still be uncordoned, so its stale cordon does not
// return when it is added again; cordon needs a host of the current fleet.
func TestSetHostUncordonAcceptsHostsOutsideTheFleet(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	const (
		removed = "ssh://builder@removed.example.com"
		inEnv   = "ssh://builder@env.example.com"
	)
	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local,"+inEnv)
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if _, err := q.ExecContext(ctx, `INSERT INTO operation_settings VALUES (1, 1, '{"docker_hosts":["local"]}')`); err != nil {
		t.Fatal(err)
	}
	if err := writeHostCordon(ctx, q.DB, removed, true); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{removed, inEnv} {
		if err := setHostCordon(ctx, io.Discard, host, true); err == nil || !strings.Contains(err.Error(), "unknown Docker host") {
			t.Errorf("cordon %s outside the fleet: %v", host, err)
		}
		if err := setHostCordon(ctx, io.Discard, host, false); err != nil {
			t.Errorf("uncordon %s: %v", host, err)
		}
	}
	states, err := readHostStates(ctx, q.DB)
	if err != nil || states[removed].cordoned || states[inEnv].cordoned {
		t.Fatalf("host states %+v, err=%v", states, err)
	}
	if err := setHostCordon(ctx, io.Discard, "ssh://builder@other.example.com", false); err == nil || !strings.Contains(err.Error(), "unknown Docker host") {
		t.Fatalf("expected unknown host error, got %v", err)
	}
}
