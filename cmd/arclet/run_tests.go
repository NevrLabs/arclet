package main

import (
	"context"
	"errors"
	"os"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/jackc/pgx/v5/pgconn"
)

func runTestsSockets(cfg *pgconn.Config) []string {
	var paths []string
	add := func(host string, port uint16) {
		if network, _ := pgconn.NetworkAddress(host, port); network == "unix" {
			paths = append(paths, host)
		}
	}
	add(cfg.Host, cfg.Port)
	for _, fallback := range cfg.Fallbacks {
		add(fallback.Host, fallback.Port)
	}
	return paths
}

func registerRunTests(ctx context.Context, e *engine.Engine, home string) error {
	cfg := e.Pool.Config().ConnConfig
	return e.RegisterRunTests(ctx, os.Getenv("ARCLET_RUN_TESTS"), os.Getenv("ARCLET_WORKSPACE"), home, runTestsSockets(&cfg.Config))
}

func runTestsDoctorChecks(home string, cfg *pgconn.Config) []check {
	file := os.Getenv("ARCLET_RUN_TESTS")
	var sockets []string
	if cfg != nil {
		sockets = runTestsSockets(cfg)
	} else {
		home = "" // A configured runner must protect the actual PG socket paths.
	}
	off, failed, err := sandbox.CheckRunTests(file, os.Getenv("ARCLET_WORKSPACE"), home, sockets)
	if off != "" {
		name := "config"
		if off == "Linux only" {
			name = "platform"
		}
		return []check{{name: "run_tests/" + name, info: off, err: errRunTestsOff}}
	}
	var out []check
	for _, name := range []string{"platform", "config", "bwrap", "cgroup", "limits", "kill-empty"} {
		c := check{name: "run_tests/" + name}
		if name == failed {
			c.err = err
		} else if err != nil && (name != "platform" && (name != "config" || failed == "config")) {
			c.err = errSkipped
		}
		out = append(out, c)
	}
	return out
}

var errRunTestsOff = errors.New("run_tests is off")
