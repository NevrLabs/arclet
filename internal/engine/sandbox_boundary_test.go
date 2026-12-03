package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSandboxOutsideEngine(t *testing.T) {
	if _, found := reflect.TypeOf(Tool{}).FieldByName("runTests"); found {
		t.Error("engine.Tool still owns run_tests registration")
	}
	entries, err := os.ReadDir(".")
	must(t, err)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		must(t, err)
		for _, token := range []string{"bwrap", "cgroup.kill", "CLONE_INTO_CGROUP", "UseCgroupFD"} {
			if bytes.Contains(source, []byte(token)) {
				t.Errorf("engine/%s still contains sandbox mechanic %q", name, token)
			}
		}
	}
}
