package app

import (
	"context"
	"database/sql"
	"fmt"
	"io"
)

func setHostCordon(ctx context.Context, out io.Writer, name string, cordoned bool) error {
	path := env("RUNQUILL_DB", "runquill.sqlite3")
	db, err := openQueueDB(path, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	label := "Docker host"
	if env("RUNQUILL_BACKEND", "docker") == "kubernetes" {
		label = "Kubernetes runner pool"
		if name != kubeHost {
			return fmt.Errorf("unknown Kubernetes runner pool %q", name)
		}
	} else {
		// Resolve hosts as status and the panel do, so hosts saved in Settings count too.
		state, err := appliedRunnerSettings(ctx, db, env("RUNQUILL_RUNNER_IMAGE", "runquill-runner:local"), 1)
		if err != nil {
			return fmt.Errorf("read runner settings from %s (start the manager to initialize the queue): %w", path, err)
		}
		fleet, ok := state.runners.runtime.(*dockerFleet)
		if !ok {
			return fmt.Errorf("unknown Docker host %q", name)
		}
		if _, err := fleet.host(name); err != nil {
			return err
		}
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

func writeHostCordon(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, name string, cordoned bool) error {
	_, err := db.ExecContext(ctx, `
        INSERT INTO docker_hosts (host, cordoned) VALUES (?, ?)
        ON CONFLICT (host) DO UPDATE SET cordoned = excluded.cordoned`, name, cordoned)
	return err
}
