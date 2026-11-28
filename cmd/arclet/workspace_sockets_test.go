package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestConfigureWorkspaceProtectsPostgresSockets(t *testing.T) {
	root, home, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	inside := filepath.Join(root, "pg")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, primary, fallback string
		refused                 bool
	}{
		{"disjoint", elsewhere, elsewhere, false},
		{"primary inside", inside, elsewhere, true},
		{"fallback inside", elsewhere, inside, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := pgxpool.ParseConfig("host=localhost dbname=arclet user=arclet sslmode=disable")
			if err != nil {
				t.Fatal("cannot parse fixture pool configuration")
			}
			cfg.MinConns, cfg.MinIdleConns = 0, 0
			cfg.ConnConfig.Host = tc.primary
			cfg.ConnConfig.Fallbacks = []*pgconn.FallbackConfig{{Host: tc.fallback, Port: cfg.ConnConfig.Port}}
			var dials atomic.Int32
			cfg.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("fixture must not dial")
			}
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal("cannot construct fixture pool")
			}
			t.Cleanup(func() {
				pool.Close()
				if dials.Load() != 0 {
					t.Error("workspace configuration attempted a database dial")
				}
			})
			e := &engine.Engine{Pool: pool}
			closeTools, err := configureWorkspace(e, home, root, false)
			if closeTools != nil {
				t.Cleanup(closeTools)
			}
			if tc.refused {
				const want = "ARCLET_WORKSPACE must be an absolute directory disjoint from ARCLET_HOME and must not contain a PostgreSQL socket directory"
				if err == nil || err.Error() != want || closeTools != nil || len(e.Tools) != 0 {
					t.Fatal("workspace with a configured PostgreSQL socket directory was not refused before installing tools")
				}
				return
			}
			if err != nil || closeTools == nil || e.Tools["read_file"].Run == nil {
				t.Fatal("disjoint workspace did not install read tools and return cleanup")
			}
		})
	}
}
