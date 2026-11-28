package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
)

func setHostCordon(ctx context.Context, out io.Writer, name string, cordoned bool) error {
	path := env("RUNQUILL_DB", "runquill.sqlite3")
	db, err := openQueueDB(path, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	var initialized bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='docker_hosts')").Scan(&initialized)
	if err == nil && !initialized {
		err = errors.New("no runner host table")
	}
	if err != nil {
		return fmt.Errorf("read runner host state in %s (start the manager to initialize the queue): %w", path, err)
	}
	label := "Docker host"
	if env("RUNQUILL_BACKEND", "docker") == "kubernetes" {
		label = "Kubernetes runner pool"
		if name != kubeHost {
			return fmt.Errorf("unknown Kubernetes runner pool %q", name)
		}
	} else if err := checkCordonHost(ctx, db, name, cordoned); err != nil {
		return err
	}
	if err := writeHostCordon(ctx, db, name, cordoned); err != nil {
		return fmt.Errorf("update runner host state in %s (start the manager to initialize the queue): %w", path, err)
	}
	mode := "uncordoned"
	if cordoned {
		mode = "cordoned"
	}
	_, err = fmt.Fprintf(out, "%s %s %s.\n", label, name, mode)
	return err
}

// checkCordonHost accepts a host of the fleet that status and the panel show, which
// includes hosts saved in Settings. Uncordon also accepts a host that has a state row
// or is in RUNQUILL_DOCKER_HOSTS, so a host removed from Settings does not keep a
// cordon that returns when the host is added again.
func checkCordonHost(ctx context.Context, db *sql.DB, name string, cordoned bool) error {
	if !cordoned {
		states, err := readHostStates(ctx, db)
		if err != nil {
			return err
		}
		if _, ok := states[name]; ok {
			return nil
		}
		if fleet, err := newDockerFleet("", env("RUNQUILL_DOCKER_HOSTS", "local")); err == nil &&
			slices.ContainsFunc(fleet.hosts, func(host docker) bool { return host.label() == name }) {
			return nil
		}
	}
	state, err := appliedRunnerSettings(ctx, db, env("RUNQUILL_RUNNER_IMAGE", "runquill-runner:local"), 1)
	if err != nil {
		return err
	}
	fleet, ok := state.runners.runtime.(*dockerFleet)
	if !ok {
		return fmt.Errorf("unknown Docker host %q", name)
	}
	_, err = fleet.host(name)
	return err
}

func writeHostCordon(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, name string, cordoned bool) error {
	_, err := db.ExecContext(ctx, `
        INSERT INTO docker_hosts (host, cordoned) VALUES (?, ?)
        ON CONFLICT (host) DO UPDATE SET cordoned = excluded.cordoned`, name, cordoned)
	return err
}
