package main

import (
	"bytes"
	"context"
	"runtime/debug"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	// The command must work end to end through the dispatch, before any
	// gateway or database is involved.
	var out bytes.Buffer
	if err := run(context.Background(), []string{"version"}, nil, &out); err != nil {
		t.Fatalf("run(version): %v", err)
	}
	if line := out.String(); !strings.HasPrefix(line, "arclet ") || !strings.Contains(line, "rev") {
		t.Fatalf("version output %q does not identify the build", line)
	}

	// A VCS-stamped build must surface the exact revision and dirty flag.
	bi := &debug.BuildInfo{
		Main: debug.Module{Path: "github.com/NevrLabs/arclet", Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "3f9c0e1d5b7a2c8e4f6a9b0c1d2e3f4a5b6c7d8e"},
			{Key: "vcs.modified", Value: "true"},
		},
	}
	out.Reset()
	if err := runVersion(&out, bi); err != nil {
		t.Fatalf("runVersion: %v", err)
	}
	line := out.String()
	if !strings.Contains(line, "3f9c0e1d5b7a2c8e4f6a9b0c1d2e3f4a5b6c7d8e") {
		t.Fatalf("version output %q lacks the VCS revision", line)
	}
	if !strings.Contains(line, "dirty") {
		t.Fatalf("version output %q lacks the dirty flag for vcs.modified=true", line)
	}

	// A build outside a git worktree (the gate workspace ships no .git) has
	// no vcs.* settings: the output must admit the revision is unknown,
	// never invent one, and never fail.
	out.Reset()
	if err := runVersion(&out, &debug.BuildInfo{}); err != nil {
		t.Fatalf("runVersion(unstamped): %v", err)
	}
	if line := out.String(); !strings.Contains(line, "rev unknown") || strings.Contains(line, "3f9c0e1d") {
		t.Fatalf("unstamped version output %q must admit the revision is unknown", line)
	}
}
