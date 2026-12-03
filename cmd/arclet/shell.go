package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/jackc/pgx/v5/pgconn"
)

func shellEnabled() (bool, error) {
	switch os.Getenv("ARCLET_SHELL") {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errors.New("ARCLET_SHELL must be 0 or 1")
	}
}

func registerShell(ctx context.Context, e *engine.Engine, home string) error {
	enabled, err := shellEnabled()
	if err != nil {
		return err
	}
	cfg := e.Pool.Config().ConnConfig
	return e.RegisterShell(ctx, enabled, os.Getenv("ARCLET_RUN_TESTS"), os.Getenv("ARCLET_WORKSPACE"), home, runTestsSockets(&cfg.Config))
}

func shellDoctorChecks(home string, cfg *pgconn.Config) []check {
	enabled, err := shellEnabled()
	if err != nil {
		return []check{{name: "shell/config", err: err}}
	}
	if !enabled {
		return []check{{name: "shell/config", info: "ARCLET_SHELL is not enabled", err: errRunTestsOff}}
	}
	var sockets []string
	if cfg != nil {
		sockets = runTestsSockets(cfg)
	} else {
		home = "" // Do not qualify without the actual database socket exclusions.
	}
	var key os.FileInfo
	if home != "" {
		key, _ = os.Stat(filepath.Join(home, "keys", "secret.key"))
	}
	c, failed, err := sandbox.LoadShellConfig(os.Getenv("ARCLET_RUN_TESTS"), os.Getenv("ARCLET_WORKSPACE"), home, sockets, key)
	if err == nil {
		failed, err = c.Qualify()
	}
	var out []check
	passed := true
	for _, name := range []string{"platform", "config", "cgroup", "bwrap", "limits", "kill-empty"} {
		x := check{name: "shell/" + name}
		if name == failed {
			x.err, passed = err, false
		} else if !passed {
			x.err = errSkipped
		}
		out = append(out, x)
	}
	return out
}
