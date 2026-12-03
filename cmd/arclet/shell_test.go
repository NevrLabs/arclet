package main

import (
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestShellOptIn(t *testing.T) {
	t.Setenv("ARCLET_WORKSPACE", "")
	t.Setenv("ARCLET_RUN_TESTS", "")
	for _, flag := range []string{"", "0", "1", "false"} {
		t.Run("flag="+flag, func(t *testing.T) {
			t.Setenv("ARCLET_SHELL", flag)
			enabled, err := shellEnabled()
			if enabled != (flag == "1") || (err != nil) != (flag == "false") {
				t.Fatalf("flag %q: enabled=%t err=%v", flag, enabled, err)
			}
			checks := shellDoctorChecks(t.TempDir(), &pgconn.Config{})
			switch flag {
			case "", "0":
				if len(checks) != 1 || checks[0].name != "shell/config" || checks[0].err != errRunTestsOff {
					t.Fatalf("expected shell off, got %+v", checks)
				}
			case "1":
				if sandbox.Supported() {
					if checks[1].name != "shell/config" || checks[1].err == nil || !strings.Contains(checks[1].err.Error(), "requires ARCLET_WORKSPACE") {
						t.Fatalf("missing workspace was not refused: %+v", checks)
					}
				} else if checks[0].name != "shell/platform" || checks[0].err == nil || checks[0].err == errRunTestsOff {
					t.Fatalf("unsupported platform was not refused: %+v", checks)
				}
			case "false":
				if len(checks) != 1 || checks[0].err == nil || checks[0].err == errRunTestsOff {
					t.Fatalf("invalid flag was not refused: %+v", checks)
				}
			}
		})
	}
}
