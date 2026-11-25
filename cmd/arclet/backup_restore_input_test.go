package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRestoreDrillUsesVerifiedBytes(t *testing.T) {
	for _, mode := range []string{"rename", "overwrite"} {
		t.Run(mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "backup")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			const original = "verified fixture bytes"
			const replacement = "different fixture bytes"
			dump := filepath.Join(dir, "arclet.dump")
			if err := os.WriteFile(dump, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(original))
			if err := os.WriteFile(filepath.Join(dir, "arclet.json"),
				[]byte(`{"file":"arclet.dump","sha256":"`+hex.EncodeToString(sum[:])+`","bytes":22}`), 0o600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			// Record what the child actually reads, from argv on the old path or stdin on the new path.
			const recorder = `#!/bin/sh
case "$#" in
  6) /bin/cat "$6" ;;
  4) /bin/cat ;;
  *) exit 2 ;;
esac > "$RECORD"
`
			if err := os.WriteFile(filepath.Join(bin, "pg_restore"), []byte(recorder), 0o700); err != nil {
				t.Fatal(err)
			}
			gotPath := filepath.Join(bin, "received")
			t.Setenv("RECORD", gotPath)
			t.Setenv("ARCLET_TEST_PSQL", filepath.Join(bin, "psql"))
			t.Setenv("ARCLET_DSN", "postgres://arclet@/arclet?host=/unused-restore-fixture&sslmode=disable")
			admin := &connectionTestAdmin{}
			scratchReached := false
			err := restoreDrill(context.Background(), []string{"--from", dump}, io.Discard,
				func(context.Context, string, engine.Limits) (drillAdmin, error) {
					target := dump
					if mode == "rename" {
						target = filepath.Join(dir, "replacement.dump")
					}
					if err := os.WriteFile(target, []byte(replacement), 0o600); err != nil {
						t.Fatal(err)
					}
					if mode == "rename" {
						if err := os.Rename(target, dump); err != nil {
							t.Fatal(err)
						}
					}
					return admin, nil
				},
				func(context.Context, string, engine.Limits) (*pgxpool.Pool, error) {
					scratchReached = true
					return nil, errors.New("synthetic connection stop")
				})
			checkBackupError(t, err, "cannot connect to the restored scratch database")
			if !scratchReached || len(admin.statements) != 2 {
				t.Fatal("fixture did not reach scratch verification and cleanup")
			}
			scratch := strings.TrimPrefix(admin.statements[0], "CREATE DATABASE ")
			if !strings.HasPrefix(scratch, scratchPrefix) ||
				!slices.Equal(admin.statements, []string{"CREATE DATABASE " + scratch, "DROP DATABASE " + scratch + " WITH (FORCE)"}) {
				t.Fatal("drill did not clean up the scratch database it created")
			}
			current, err := os.ReadFile(dump)
			if err != nil || string(current) != replacement {
				t.Fatal("fixture did not replace the source bytes")
			}
			got, err := os.ReadFile(gotPath)
			if err != nil {
				t.Fatal("restore recorder did not capture an input")
			}
			if string(got) != original {
				t.Error("restore child did not receive the verified bytes")
			}
		})
	}
}
