package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSocketPathUsesCleanHome(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "arclet")
	// The skipped component does not exist. Creation and lookup must both
	// use the same lexical path that Arclet uses for the socket.
	t.Setenv("ARCLET_HOME", base+"/unused/../arclet")
	for _, create := range []bool{true, false} {
		got, err := socketPath(create)
		if err != nil || got != filepath.Join(home, "gateway.sock") {
			t.Fatalf("socketPath(%t) = %q, %v", create, got, err)
		}
	}
	if err := os.Chmod(home, 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := socketPath(false); err == nil || got != "" {
		t.Fatal("socketPath accepted a non-private home")
	}
}
