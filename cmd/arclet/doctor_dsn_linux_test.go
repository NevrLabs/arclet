package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestDoctorUsesConfiguredSocketsAfterTransportRefusal(t *testing.T) {
	const cgroupRoot = "/sys/fs/cgroup"
	entries, err := os.ReadDir(cgroupRoot)
	if err != nil {
		t.Skip("requires a readable cgroup hierarchy")
	}
	var cgroup string
	for _, entry := range entries {
		if entry.IsDir() {
			cgroup = filepath.Join(cgroupRoot, entry.Name())
			break
		}
	}
	if cgroup == "" {
		t.Skip("requires a cgroup child directory (read-only is sufficient)")
	}

	pinDoctorEnv(t, doctorHome(t))
	workspace, elsewhere := t.TempDir(), t.TempDir()
	file := filepath.Join(elsewhere, "runner.json")
	// Empty templates stop qualification after the protected-path check,
	// without attempting sandbox execution or writing to the cgroup.
	if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"cgroup_parent":%q,"templates":{}}`, cgroup)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARCLET_RUN_TESTS", file)
	t.Setenv("ARCLET_WORKSPACE", workspace)
	for _, tc := range []struct {
		name, primary, fallback, want string
	}{
		{"outside workspace", elsewhere, elsewhere, "invalid config or workspace binding"},
		{"primary in workspace", workspace, elsewhere, "workspace overlaps or cannot verify a protected path"},
		{"fallback in workspace", elsewhere, workspace, "workspace overlaps or cannot verify a protected path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The final TCP host makes the engine reject the DSN before dialing.
			t.Setenv("ARCLET_DSN", fmt.Sprintf("host='%s,%s,db.example.test' dbname=arclet user=arclet sslmode=disable", tc.primary, tc.fallback))
			checks := doctorChecks(t.Context())
			if c := findCheck(t, checks, "ARCLET_DSN"); c.err != nil || c.info != "unix socket" {
				t.Fatal("doctor did not report the parsed Unix primary")
			}
			if c := findCheck(t, checks, "database"); !errors.Is(c.err, engine.ErrInsecureTransport) {
				t.Fatal("expected transport refusal before dialing")
			}
			if c := findCheck(t, checks, "run_tests/config"); c.err == nil || c.err.Error() != tc.want {
				t.Fatalf("runner config diagnostic = %v, want %q", c.err, tc.want)
			}
		})
	}
}
