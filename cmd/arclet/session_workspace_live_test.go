//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/sandbox"
)

func TestMain(m *testing.M) {
	if code, guest := sandbox.RunTestsGuest(os.Args[1:]); guest {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func TestSessionWorkspaceLegacyDefaultOnly(t *testing.T) {
	parent := os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP")
	if parent == "" {
		t.Skip("requires a delegated cgroup v2 parent")
	}
	f := newWorkspaceACP(t)
	t.Setenv("ARCLET_WORKSPACE_ROOTS", "") // equivalent to unset in gateway configuration
	config := filepath.Join(os.Getenv("ARCLET_HOME"), "run-tests.json")
	f.write(filepath.Dir(config), filepath.Base(config), fmt.Sprintf(`{"cgroup_parent":%q,"templates":{"probe":{"argv":["/usr/bin/dash","-c","cat /workspace/same.txt"]}}}`, parent))
	t.Setenv("ARCLET_RUN_TESTS", config)
	client, stop := f.start()
	p := connectACPPeer(t, f.ctx, client)
	s := f.open(p, 2, f.b).Result.SessionID
	f.prompt(p, 3, s, "edit", false)
	read := func(root string) string {
		data, err := os.ReadFile(filepath.Join(root, "same.txt"))
		stepMust(t, err)
		return string(data)
	}
	if read(f.defaultRoot) != "edited" || read(f.b) != "project-B" {
		t.Fatal("legacy write did not edit only the default target")
	}
	f.prompt(p, 4, s, "test default", false)
	if got := f.result(s, "run_tests"); !strings.Contains(got, `"status": "exited"`) || !strings.Contains(got, `"output": "edited"`) {
		t.Fatalf("run_tests did not launch in the default workspace: %s", got)
	}
	var key string
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT u.op_key FROM arclet_core.workspace_undo u JOIN arclet_core.intent i USING (op_key) JOIN arclet_core.task c ON c.id=i.task_id WHERE c.session_id=$1 AND u.disposition='applied'`, s).Scan(&key))
	stop()
	stepMust(t, run(f.ctx, []string{"workspace", "undo", key}, nil, io.Discard))
	if read(f.defaultRoot) != "default-marker" || read(f.b) != "project-B" {
		t.Fatal("legacy undo did not restore only the default target")
	}
}
