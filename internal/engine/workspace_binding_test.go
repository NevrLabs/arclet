package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/NevrLabs/arclet/internal/sandbox"
)

func workspaceBindingFixture(t *testing.T) (*Engine, string, string) {
	t.Helper()
	root, home := t.TempDir(), t.TempDir()
	rootInfo, err := os.Stat(root)
	must(t, err)
	homeInfo, err := os.Stat(home)
	must(t, err)
	host, err := os.Hostname()
	must(t, err)
	r, h := rootInfo.Sys().(*syscall.Stat_t), homeInfo.Sys().(*syscall.Stat_t)
	scope := fmt.Sprintf("%q:%d:%d:%d:%d", host, r.Dev, r.Ino, h.Dev, h.Ino)
	canonical, err := filepath.EvalSymlinks(root)
	must(t, err)
	e := &Engine{Workspace: WorkspaceBinding{Scope: scope, Root: rootInfo, Path: canonical}, Tools: map[string]Tool{
		"read_file": {Scope: scope},
	}}
	return e, root, home
}

func TestWorkspaceBindingWritesWithoutReadFile(t *testing.T) {
	e, _, _ := workspaceBindingFixture(t)
	delete(e.Tools, "read_file")
	e.ConfigureSessionWorkspaces(nil, e.Workspace, false, nil, true)
	w, closeRoot, err := e.openWorkspaceWriter(e.Workspace)
	must(t, err)
	defer closeRoot()
	wantEq(t, "writer scope", w.scope, e.Workspace.Scope)
	for _, name := range []string{"write_file", "edit_file"} {
		wantEq(t, name+" definition has no root", e.Tools[name].Scope, "")
	}
}

func TestWorkspaceBindingWritesRefuseProtectedIdentity(t *testing.T) {
	e, root, home := workspaceBindingFixture(t)
	key := filepath.Join(home, "fixture-key")
	const contents = "synthetic protected file\n"
	must(t, os.WriteFile(key, []byte(contents), 0600))
	info, err := os.Stat(key)
	must(t, err)
	e.Workspace.Key = info
	must(t, os.Link(key, filepath.Join(root, "same-file")))
	must(t, os.WriteFile(filepath.Join(root, "ordinary"), []byte(contents), 0600))
	delete(e.Tools, "read_file")
	w, closeRoot, err := e.openWorkspaceWriter(e.Workspace)
	must(t, err)
	defer closeRoot()
	p, _, err := w.Parent(t.Context(), "ordinary")
	must(t, err)
	defer p.Close()
	_, _, err = w.Snapshot(t.Context(), p, "ordinary", false)
	must(t, err)
	_, _, err = w.Snapshot(t.Context(), p, "same-file", false)
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("multiple links: want EPERM, got %v", err)
	}
	// With one link left, only the pinned key identity can reject the file.
	must(t, os.Remove(key))
	_, _, err = w.Snapshot(t.Context(), p, "same-file", false)
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("same protected inode with one link: want EPERM, got %v", err)
	}
}

func TestWorkspaceBindingWritesRejectReplacedRoot(t *testing.T) {
	e, root, _ := workspaceBindingFixture(t)
	delete(e.Tools, "read_file")
	must(t, os.Rename(root, root+"-old"))
	must(t, os.Mkdir(root, 0700))
	_, closeRoot, err := e.openWorkspaceWriter(e.Workspace)
	if err == nil {
		closeRoot()
		t.Fatal("writes accepted a replacement of the pinned root")
	}
	wantEq(t, "root refusal", err.Error(), ErrWorkspaceRefused.Error())
}

func TestWorkspaceBindingRunTestsWithoutReadFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("run_tests registration requires Linux")
	}
	// Registration only reads cgroup metadata; it does not qualify or run a sandbox.
	const cgroups = "/sys/fs/cgroup"
	entries, err := os.ReadDir(cgroups)
	must(t, err)
	var parent string
	for _, entry := range entries {
		if entry.IsDir() {
			parent = filepath.Join(cgroups, entry.Name())
			break
		}
	}
	if parent == "" {
		t.Fatal("fixture needs an existing cgroup directory")
	}
	db := newEngine(t, newDB(t), "binding", fastLimits())
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprint("replaced=", replaced), func(t *testing.T) {
			e, root, home := workspaceBindingFixture(t)
			e.Pool = db.Pool
			delete(e.Tools, "read_file")
			file := filepath.Join(home, "run-tests.json")
			raw := fmt.Sprintf(`{"cgroup_parent":%q,"templates":{"unit":{"argv":["/usr/bin/true"]}}}`, parent)
			must(t, os.WriteFile(file, []byte(raw), 0600))
			want := callDigest(e.Workspace.Scope + "\x00" + callDigest(raw) + "\x00" + sandbox.Profile)
			if replaced {
				root, want = t.TempDir(), ""
			}
			must(t, e.RegisterRunTests(t.Context(), file, root, home, nil))
			tool := e.Tools[runTestsName]
			wantEq(t, "runner scope", tool.Scope, want)
			wantEq(t, "bound runner accepts allowlisted arguments", tool.ValidateArgs(json.RawMessage(`{"name":"unit"}`)), !replaced)
		})
	}
}
