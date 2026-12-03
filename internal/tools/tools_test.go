package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/secrets"
)

// layout: ws/ is the workspace; out/ is a sibling the tools must never reach.
func layout(t *testing.T) (ws, out string) {
	t.Helper()
	dir := t.TempDir()
	ws, out = filepath.Join(dir, "ws"), filepath.Join(dir, "out")
	for _, d := range []string{ws, out, filepath.Join(ws, "sub"), filepath.Join(ws, "many"), filepath.Join(ws, ".git")} {
		must(t, os.Mkdir(d, 0o755))
	}
	write := func(name, body string) { must(t, os.WriteFile(name, []byte(body), 0o644)) }
	write(filepath.Join(ws, "a.txt"), "one\ntwo\nthree\n")
	write(filepath.Join(ws, "sub", "b.go"), "package b\n// needle here\n")
	write(filepath.Join(ws, ".git", "config"), "needle in git\n")
	write(filepath.Join(ws, "bin"), "a\x00b")
	write(filepath.Join(ws, "big"), strings.Repeat("x", maxFileBytes+1))
	write(filepath.Join(out, "secret.txt"), "needle leak\n")
	for i := range maxEntries + 10 {
		write(filepath.Join(ws, "many", fmt.Sprintf("f%03d", i)), "")
	}
	must(t, os.Symlink("../out/secret.txt", filepath.Join(ws, "link-out")))
	must(t, os.Symlink("../out", filepath.Join(ws, "dir-out")))
	must(t, os.Symlink("/dev/null", filepath.Join(ws, "dev")))
	must(t, os.Symlink("a.txt", filepath.Join(ws, "link-in")))
	must(t, syscall.Mkfifo(filepath.Join(ws, "fifo"), 0o644))
	return ws, out
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// call runs a tool with a deadline so a blocking open (FIFO) fails the test instead of hanging it.
func call(t *testing.T, ws, tool, args string) (map[string]any, error) {
	t.Helper()
	set, _, closeRoot, err := ReadOnly(ws, "")
	must(t, err)
	t.Cleanup(func() { must(t, closeRoot()) })
	tl, ok := set[tool]
	if !ok || tl.Replay != "safe" || !json.Valid(tl.Schema) || tl.Description == "" {
		t.Fatalf("tool %s missing or not declared safe with a schema", tool)
	}
	type result struct {
		v   any
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := tl.Run(t.Context(), json.RawMessage(args), "op")
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		b, err := json.Marshal(r.v)
		must(t, err)
		var m map[string]any
		must(t, json.Unmarshal(b, &m))
		return m, nil
	case <-time.After(5 * time.Second):
		t.Fatalf("%s %s did not return", tool, args)
		return nil, nil
	}
}

func wantErr(t *testing.T, ws, tool, args, want string) {
	t.Helper()
	got, err := call(t, ws, tool, args)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s %s = %v, %v; want error containing %q", tool, args, got, err, want)
	}
	if strings.Contains(err.Error(), "leak") || strings.Contains(err.Error(), filepath.Dir(ws)) {
		t.Fatalf("error leaks outside content or the host path: %v", err)
	}
}

func TestWorkspaceRoot(t *testing.T) {
	ws, _ := layout(t)
	for _, c := range []struct{ root, home string }{
		{"relative/dir", ""},
		{filepath.Join(ws, "a.txt"), ""},
		{ws, filepath.Join(ws, "sub")}, // the tools could read the install's keys
		{ws, ws},
		{filepath.Join(ws, "dir-out"), filepath.Join(filepath.Dir(ws), "out")}, // through a link
	} {
		if _, _, _, err := ReadOnly(c.root, c.home); err == nil {
			t.Fatalf("workspace %q with home %q accepted", c.root, c.home)
		}
	}
	if _, _, _, err := ReadOnly(filepath.Join(ws, "sub"), ws); err == nil {
		t.Fatal("workspace inside home accepted")
	}
	t.Run("case alias", func(t *testing.T) {
		alias := filepath.Join(filepath.Dir(ws), "WS")
		a, err := os.Stat(alias)
		if os.IsNotExist(err) {
			t.Skip("case-sensitive filesystem")
		}
		must(t, err)
		b, err := os.Stat(ws)
		must(t, err)
		if !os.SameFile(a, b) {
			t.Fatal("fixture paths are not aliases")
		}
		if _, _, _, err := ReadOnly(alias, filepath.Join(ws, "sub")); err == nil {
			t.Fatal("case alias overlaps home")
		}
	})
}

func TestWorkspaceRetainsOpenedDirectory(t *testing.T) {
	ws, home := layout(t)
	set, _, closeRoot, err := ReadOnly(ws, home)
	must(t, err)
	t.Cleanup(func() { must(t, closeRoot()) })
	must(t, os.Rename(ws, ws+"-moved"))
	must(t, os.Symlink(home, ws))
	for _, check := range []struct{ tool, args, want string }{
		{"read_file", `{"path":"a.txt"}`, `one\ntwo\nthree`},
		{"list_dir", `{}`, `"name":"a.txt"`},
		{"search", `{"pattern":"needle"}`, `sub/b.go`},
	} {
		t.Run(check.tool, func(t *testing.T) {
			res, err := set[check.tool].Run(t.Context(), json.RawMessage(check.args), "op")
			must(t, err)
			b, err := json.Marshal(res)
			must(t, err)
			if !strings.Contains(string(b), check.want) || strings.Contains(string(b), "needle leak") || strings.Contains(string(b), "secret.txt\"") {
				t.Fatal("tool did not stay on the original workspace directory")
			}
		})
	}
}

func TestWorkspaceScope(t *testing.T) {
	ws, home := layout(t)
	scope := func(path string) string {
		t.Helper()
		set, _, closeRoot, err := ReadOnly(path, home)
		must(t, err)
		defer closeRoot()
		return set["read_file"].Scope
	}
	original := scope(ws)
	alias := filepath.Join(filepath.Dir(ws), "alias")
	must(t, os.Symlink(ws, alias))
	if original == "" || original != scope(ws) || original != scope(alias) {
		t.Error("reopening the same workspace must preserve its scope")
	}
	must(t, os.Rename(ws, ws+"-moved"))
	must(t, os.Mkdir(ws, 0700))
	if original == scope(ws) {
		t.Error("a replacement directory must not inherit the original workspace scope")
	}
}

func TestWorkspaceProtectsKeyIdentity(t *testing.T) {
	ws, home := layout(t)
	must(t, secrets.InitKey(home))
	must(t, os.Link(secrets.KeyPath(home), filepath.Join(ws, "linked-key")))
	set, _, closeRoot, err := ReadOnly(ws, home)
	must(t, err)
	t.Cleanup(func() { must(t, closeRoot()) })
	if _, err := set["read_file"].Run(t.Context(), json.RawMessage(`{"path":"linked-key"}`), "op"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("hard-linked key was not refused: %v", err)
	}
}

func TestReadFile(t *testing.T) {
	ws, _ := layout(t)
	got, err := call(t, ws, "read_file", `{"path":"a.txt","start_line":2,"max_lines":1}`)
	must(t, err)
	if got["content"] != "two\n" || got["start_line"] != 2.0 || got["end_line"] != 2.0 || got["total_lines"] != 3.0 || got["truncated"] != true {
		t.Fatalf("window = %v", got)
	}
	got, err = call(t, ws, "read_file", `{"path":"link-in"}`)
	must(t, err)
	if got["content"] != "one\ntwo\nthree\n" || got["truncated"] != false {
		t.Fatalf("symlink inside the workspace = %v", got)
	}
	for _, c := range []struct{ args, want string }{
		{`{"path":"../out/secret.txt"}`, "refused"},
		{`{"path":"sub/../../out/secret.txt"}`, "refused"},
		{`{"path":"` + filepath.Join(filepath.Dir(ws), "out", "secret.txt") + `"}`, "refused"},
		{`{"path":"link-out"}`, "refused"},
		{`{"path":"dir-out/secret.txt"}`, "refused"},
		{`{"path":"dev"}`, "refused"},
		{`{"path":"fifo"}`, "not a regular file"},
		{`{"path":"sub"}`, "not a regular file"},
		{`{"path":"big"}`, "exceeds 1 MiB"},
		{`{"path":"bin"}`, "binary"},
		{`{"path":"missing"}`, "not found"},
		{`{"path":"a.txt","start_line":9}`, "beyond"},
		{`{"path":""}`, "invalid arguments"},
		{`{"path":"a.txt","mode":"w"}`, "invalid arguments"},
	} {
		wantErr(t, ws, "read_file", c.args, c.want)
	}
}

func TestReadFileByteCap(t *testing.T) {
	ws, _ := layout(t)
	line := strings.Repeat("y", 100) + "\n"
	must(t, os.WriteFile(filepath.Join(ws, "long"), []byte(strings.Repeat(line, 1000)), 0o644))
	got, err := call(t, ws, "read_file", `{"path":"long"}`)
	must(t, err)
	if c := got["content"].(string); len(c) > maxReadBytes || len(c) == 0 || got["truncated"] != true || got["end_line"] != float64(len(c)/len(line)) {
		t.Fatalf("byte cap: %d bytes, %v", len(c), got["end_line"])
	}
	must(t, os.WriteFile(filepath.Join(ws, "wide"), []byte(strings.Repeat("z", maxReadBytes*2)), 0o644))
	got, err = call(t, ws, "read_file", `{"path":"wide"}`)
	must(t, err)
	if c := got["content"].(string); len(c) != maxReadBytes || got["truncated"] != true {
		t.Fatalf("one oversize line: %d bytes", len(c))
	}
}

func TestListDir(t *testing.T) {
	ws, _ := layout(t)
	got, err := call(t, ws, "list_dir", `{}`)
	must(t, err)
	b, _ := json.Marshal(got["entries"])
	for _, want := range []string{`{"name":"a.txt","size":14,"type":"file"}`, `{"name":"sub","type":"dir"}`,
		`{"name":"link-out","type":"symlink"}`, `{"name":"fifo","type":"other"}`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("entries %s missing %s", b, want)
		}
	}
	got, err = call(t, ws, "list_dir", `{"path":"many"}`)
	must(t, err)
	if n := len(got["entries"].([]any)); n != maxEntries || got["truncated"] != true {
		t.Fatalf("entry cap: %d entries, truncated %v", n, got["truncated"])
	}
	for _, c := range []struct{ args, want string }{
		{`{"path":".."}`, "refused"},
		{`{"path":"dir-out"}`, "refused"},
		{`{"path":"a.txt"}`, "not a directory"},
		{`{"path":"fifo"}`, "not a directory"},
	} {
		wantErr(t, ws, "list_dir", c.args, c.want)
	}
}

func TestSearch(t *testing.T) {
	ws, _ := layout(t)
	got, err := call(t, ws, "search", `{"pattern":"needle"}`)
	must(t, err)
	if b, _ := json.Marshal(got["matches"]); string(b) != `[{"line":2,"path":"sub/b.go","text":"// needle here"}]` {
		t.Fatalf("matches = %s (symlinks, .git and files outside must be skipped)", b)
	}
	got, err = call(t, ws, "search", `{"pattern":"^t(wo|hree)$","regex":true,"path":"a.txt"}`)
	must(t, err)
	if n := len(got["matches"].([]any)); n != 2 {
		t.Fatalf("regex matches = %v", got)
	}
	must(t, os.WriteFile(filepath.Join(ws, "hits"), []byte(strings.Repeat("hit\n", maxMatches+5)), 0o644))
	got, err = call(t, ws, "search", `{"pattern":"hit","path":"hits"}`)
	must(t, err)
	if n := len(got["matches"].([]any)); n != maxMatches || got["truncated"] != true {
		t.Fatalf("match cap: %d, truncated %v", n, got["truncated"])
	}
	for _, c := range []struct{ args, want string }{
		{`{"pattern":"needle","path":".."}`, "refused"},
		{`{"pattern":"needle","path":"dir-out"}`, "refused"},
		{`{"pattern":"(","regex":true}`, "invalid regex"},
		{`{"pattern":""}`, "invalid arguments"},
		{`{"pattern":"` + strings.Repeat("a", 300) + `"}`, "invalid arguments"},
	} {
		wantErr(t, ws, "search", c.args, c.want)
	}
	searchTimeout = 0
	t.Cleanup(func() { searchTimeout = 5 * time.Second })
	wantErr(t, ws, "search", `{"pattern":"needle"}`, "timed out")
}

func TestSearchSkipsExplicitSymlink(t *testing.T) {
	ws, _ := layout(t)
	must(t, os.Symlink("sub", filepath.Join(ws, "link-sub")))
	for _, tc := range []struct{ path, pattern string }{
		{"link-in", "two"},
		{"link-sub", "needle"},
	} {
		got, err := call(t, ws, "search", fmt.Sprintf(`{"path":%q,"pattern":%q}`, tc.path, tc.pattern))
		must(t, err)
		if len(got["matches"].([]any)) != 0 || got["truncated"] != false {
			t.Errorf("search at %s = %v; want no matches and no truncation", tc.path, got)
		}
	}
}

func TestSearchEntryBudget(t *testing.T) {
	ws := t.TempDir()
	for i := range 1025 {
		must(t, os.WriteFile(filepath.Join(ws, fmt.Sprintf("f%04d", i)), nil, 0o600))
	}
	got, err := call(t, ws, "search", `{"pattern":"not here"}`)
	must(t, err)
	if len(got["matches"].([]any)) != 0 || got["truncated"] != true {
		t.Fatalf("wide search = %v; want no matches and truncated", got)
	}
	must(t, os.Remove(filepath.Join(ws, "f1024")))
	got, err = call(t, ws, "search", `{"pattern":"not here"}`)
	must(t, err)
	if got["truncated"] != false {
		t.Fatalf("exact-bound search = %v; want no truncation", got)
	}
}

func TestSearchStopsTraversalAfterCancellation(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"first", "second"} {
		must(t, os.WriteFile(filepath.Join(ws, name), nil, 0o600))
	}
	root, err := os.OpenRoot(ws)
	must(t, err)
	t.Cleanup(func() { must(t, root.Close()) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	visits := 0
	workspace{root: root}.walkSearch(ctx, ".", os.ModeDir, func(string) bool {
		visits++
		cancel()
		return true
	})
	if visits != 1 {
		t.Fatalf("visited %d files; want one before cancellation", visits)
	}
}

func TestCancelledContext(t *testing.T) {
	ws, _ := layout(t)
	set, _, closeRoot, err := ReadOnly(ws, "")
	must(t, err)
	t.Cleanup(func() { must(t, closeRoot()) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := set["search"].Run(ctx, json.RawMessage(`{"pattern":"needle"}`), "op"); err == nil {
		t.Fatal("search ran on a cancelled context")
	}
}
