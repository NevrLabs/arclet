package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupPublication(t *testing.T) {
	for _, mode := range []string{"complete", "invalid", "collision", "legacy-key-flag"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "backups")
			const payload = "synthetic archive"
			const old = "previous good backup"
			previous := filepath.Join(out, "arclet-20000101T000000Z")
			if err := os.MkdirAll(previous, 0o700); err != nil {
				t.Fatal(err)
			}
			priorFiles := map[string]string{"prior.dump": old, "prior.json": `{"file":"prior.dump"}`}
			for name, data := range priorFiles {
				if err := os.WriteFile(filepath.Join(previous, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			bins := map[string]string{
				"pg_dump": `#!/bin/sh
					set -eu
					test "$#" = 4
					test "$1" = -Fc
					test "$2" = -f
					test "$4" = --no-password
					printf '%s' 'synthetic archive' > "$3"
					: > "$FIXTURE_DUMP_RAN"
				`,
				"pg_restore": `#!/bin/sh
					set -eu
					test "$#" = 2 && test "$1" = --list
					test "$(cat "$2")" = 'synthetic archive'
					: > "$FIXTURE_LIST_RAN"
					case "$FIXTURE_MODE" in
						invalid) printf '%s\n' 'synthetic-list-stderr-marker' >&2; exit 7 ;;
						collision)
							name=${2##*/}
							collision="$FIXTURE_OUT/${name%.dump}"
							mkdir -m 700 "$collision"
							printf '%s' "$collision" > "$FIXTURE_COLLISION"
							;;
					esac
				`,
			}
			for name, body := range bins {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			dumpRan := filepath.Join(dir, "dump-ran")
			listRan := filepath.Join(dir, "list-ran")
			collisionFile := filepath.Join(dir, "collision")
			t.Setenv("ARCLET_TEST_PSQL", filepath.Join(dir, "psql"))
			t.Setenv("ARCLET_DSN", backupTestDSN)
			t.Setenv("ARCLET_HOME", filepath.Join(dir, "unused-install"))
			t.Setenv("FIXTURE_DUMP_RAN", dumpRan)
			t.Setenv("FIXTURE_LIST_RAN", listRan)
			t.Setenv("FIXTURE_COLLISION", collisionFile)
			t.Setenv("FIXTURE_OUT", out)
			t.Setenv("FIXTURE_MODE", mode)

			args := []string{"backup", "--out", out}
			if mode == "legacy-key-flag" {
				args = append(args, "--include-key")
			}
			var output bytes.Buffer
			err, stderr := captureBackupStderr(t, func() error {
				return run(context.Background(), args, nil, &output)
			})
			if stderr != "" || strings.Contains(output.String(), "synthetic-list-stderr-marker") ||
				(err != nil && strings.Contains(err.Error(), "synthetic-list-stderr-marker")) {
				t.Error("raw archive-list diagnostics escaped")
			}
			for name, want := range priorFiles {
				if data, err := os.ReadFile(filepath.Join(previous, name)); err != nil || string(data) != want {
					t.Fatal("previous backup changed")
				}
			}
			entries, readErr := os.ReadDir(out)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "legacy-key-flag" {
				if _, statErr := os.Stat(dumpRan); !errors.Is(statErr, os.ErrNotExist) {
					t.Error("legacy key flag reached pg_dump")
				}
				if err == nil || output.Len() != 0 || len(entries) != 1 {
					t.Error("legacy key flag did not fail before any backup write")
				}
				return
			}
			if _, statErr := os.Stat(dumpRan); statErr != nil {
				t.Fatal("fixture did not reach pg_dump")
			}
			if mode == "invalid" && err == nil {
				t.Error("archive rejected by pg_restore --list was published")
			}
			if _, statErr := os.Stat(listRan); statErr != nil {
				t.Error("backup did not run offline archive list check")
			}
			if mode != "complete" {
				wantEntries := 1
				if mode == "collision" {
					wantEntries++
					path, readErr := os.ReadFile(collisionFile)
					if readErr != nil {
						t.Error("fixture did not establish publication collision")
					} else if children, err := os.ReadDir(string(path)); err != nil || len(children) != 0 {
						t.Error("backup replaced the occupied directory")
					}
				}
				if err == nil || output.Len() != 0 || len(entries) != wantEntries {
					t.Error("failed backup left published output or staging data")
				}
				return
			}

			if err != nil || len(entries) != 2 || !entries[1].IsDir() {
				t.Fatal("backup did not publish one complete directory")
			}
			published := filepath.Join(out, entries[1].Name())
			dump := filepath.Join(published, entries[1].Name()+".dump")
			manifest := strings.TrimSuffix(dump, ".dump") + ".json"
			for path, mode := range map[string]os.FileMode{out: 0o700, published: 0o700, dump: 0o600, manifest: 0o600} {
				if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != mode || info.IsDir() != (mode == 0o700) {
					t.Fatalf("unexpected backup file type or mode for %s", filepath.Base(path))
				}
			}
			if files, err := os.ReadDir(published); err != nil || len(files) != 2 {
				t.Fatal("published directory must contain only the dump and manifest")
			}
			data, err := os.ReadFile(dump)
			if err != nil || string(data) != payload {
				t.Fatal("published archive changed")
			}
			raw, err := os.ReadFile(manifest)
			var got backupManifest
			sum := sha256.Sum256(data)
			if err != nil || json.Unmarshal(raw, &got) != nil || got.File != filepath.Base(dump) ||
				got.Bytes != int64(len(data)) || got.Sha256 != hex.EncodeToString(sum[:]) {
				t.Fatal("published manifest does not describe the archive")
			}
		})
	}
}
