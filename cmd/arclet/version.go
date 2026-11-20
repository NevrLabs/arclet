package main

import (
	"fmt"
	"io"
	"runtime/debug"
)

// runVersion reports the module version and the VCS provenance the Go
// toolchain stamped into the binary. A build outside a git worktree (the
// gate workspace ships no .git) carries no vcs.* settings: report the
// revision as unknown rather than inventing one.
func runVersion(out io.Writer, bi *debug.BuildInfo) error {
	version, rev, flag := "unknown", "unknown", "clean"
	if bi != nil {
		if bi.Main.Version != "" {
			version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				if s.Value == "true" {
					flag = "dirty"
				}
			}
		}
	}
	_, err := fmt.Fprintf(out, "arclet %s rev %s %s\n", version, rev, flag)
	return err
}
