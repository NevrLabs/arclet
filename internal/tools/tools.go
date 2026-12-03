// Package tools provides the built-in read-only tools, confined to one
// operator-chosen workspace directory.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

const (
	maxFileBytes     = 1 << 20  // largest file read or searched
	maxReadBytes     = 16 << 10 // content returned by one read_file
	maxLines         = 2000
	maxEntries       = 200
	maxMatches       = 100
	maxLineText      = 200
	maxPattern       = 256
	maxSearchEntries = 1024
)

var searchTimeout = 5 * time.Second

var (
	errRefused   = errors.New("path refused: it must stay inside the workspace")
	errWorkspace = errors.New("ARCLET_WORKSPACE must be an absolute directory disjoint from ARCLET_HOME and must not contain a PostgreSQL socket directory")
)

// ReadOnly pins the approved directory until the caller closes it.
func ReadOnly(root, home string, sockets ...string) (set map[string]engine.Tool, binding engine.WorkspaceBinding, closeRoot func() error, err error) {
	if !filepath.IsAbs(root) {
		return nil, binding, nil, errWorkspace
	}
	dir, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, binding, nil, errWorkspace
	}
	handle, err := os.OpenRoot(dir)
	if err != nil {
		return nil, binding, nil, errWorkspace
	}
	return readOnlyRoot(handle, dir, home, sockets)
}

func readOnlyRoot(handle *os.Root, dir, home string, sockets []string) (set map[string]engine.Tool, binding engine.WorkspaceBinding, closeRoot func() error, err error) {
	defer func() {
		if closeRoot == nil {
			handle.Close()
		}
	}()
	info, mount, err := workspaceIdentity(handle, dir)
	if err != nil {
		return nil, binding, nil, errWorkspace
	}
	rootID, ok := info.Sys().(*syscall.Stat_t)
	host, err := os.Hostname()
	if !ok || err != nil || host == "" {
		return nil, binding, nil, errWorkspace
	}
	scope := fmt.Sprintf("%q:%d:%d", host, rootID.Dev, rootID.Ino)
	w := workspace{root: handle}
	if home != "" {
		home, err = filepath.EvalSymlinks(home)
		if err != nil {
			return nil, binding, nil, errWorkspace
		}
		homeInfo, err := os.Stat(home)
		if err != nil || !homeInfo.IsDir() {
			return nil, binding, nil, errWorkspace
		}
		if err := checkDisjoint(info, dir, homeInfo, home); err != nil {
			return nil, binding, nil, err
		}
		homeID, ok := homeInfo.Sys().(*syscall.Stat_t)
		if !ok {
			return nil, binding, nil, errWorkspace
		}
		scope += fmt.Sprintf(":%d:%d", homeID.Dev, homeID.Ino)
		w.key, err = os.Stat(secrets.KeyPath(home))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, binding, nil, errWorkspace
		}
	}
	for _, socket := range sockets {
		path, err := filepath.EvalSymlinks(socket)
		if err != nil {
			return nil, binding, nil, errWorkspace
		}
		socketInfo, err := os.Stat(path)
		if err != nil {
			return nil, binding, nil, errWorkspace
		}
		if err := checkDisjoint(info, dir, socketInfo, path); err != nil {
			return nil, binding, nil, err
		}
	}
	current, err := os.Stat(dir)
	if err != nil || !os.SameFile(info, current) {
		return nil, binding, nil, errWorkspace
	}
	return w.definitions(scope), engine.WorkspaceBinding{Scope: scope, Key: w.key, Root: info, Path: dir, Mount: mount}, handle.Close, nil
}

// ReadDefinitions reserves the built-ins without a live root or closures.
func ReadDefinitions() map[string]engine.Tool {
	return (workspace{}).definitions("")
}

func (w workspace) definitions(scope string) map[string]engine.Tool {
	tool := func(desc, schema string, run func(context.Context, json.RawMessage) (any, error)) engine.Tool {
		t := engine.Tool{Version: 1, Replay: "safe", Description: desc, Schema: json.RawMessage(schema), Scope: scope}
		if w.root != nil {
			t.Run = func(ctx context.Context, args json.RawMessage, _ string) (any, error) { return run(ctx, args) }
		}
		return t
	}
	return map[string]engine.Tool{
		"read_file": tool("Read a UTF-8 text file in the workspace. Returns at most 16 KiB of whole lines from start_line.",
			`{"type":"object","properties":{"path":{"type":"string","description":"relative to the workspace"},`+
				`"start_line":{"type":"integer","minimum":1},"max_lines":{"type":"integer","minimum":1,"maximum":2000}},`+
				`"required":["path"],"additionalProperties":false}`, w.readFile),
		"list_dir": tool("List a workspace directory (at most 200 entries).",
			`{"type":"object","properties":{"path":{"type":"string","description":"relative to the workspace; default ."}},`+
				`"additionalProperties":false}`, w.listDir),
		"search": tool("Search text files in the workspace for a substring or RE2 regex, line by line (at most 100 matches; skips .git, symlinks and binary files).",
			`{"type":"object","properties":{"pattern":{"type":"string"},"regex":{"type":"boolean"},`+
				`"path":{"type":"string","description":"file or directory relative to the workspace; default ."}},`+
				`"required":["pattern"],"additionalProperties":false}`, w.search),
	}
}

// checkDisjoint refuses nesting in either direction. SameFile covers aliases;
// an unreadable ancestor is a verification error, not a policy verdict.
func checkDisjoint(a fs.FileInfo, aPath string, b fs.FileInfo, bPath string) error {
	for _, check := range []struct {
		other fs.FileInfo
		path  string
	}{{a, bPath}, {b, aPath}} {
		for path := check.path; ; path = filepath.Dir(path) {
			info, err := os.Stat(path)
			if err != nil || !info.IsDir() {
				return errWorkspace
			}
			if os.SameFile(check.other, info) {
				return engine.ErrWorkspaceRefused
			}
			if filepath.Dir(path) == path {
				break
			}
		}
	}
	return nil
}

type workspace struct {
	root *os.Root
	key  fs.FileInfo
}

func decode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("invalid arguments")
	}
	return nil
}

// stat resolves name inside the pinned workspace. os.Root refuses escaping
// symlinks; IsLocal rejects absolute and lexically escaping names up front.
func (w workspace) stat(name string) (fs.FileInfo, error) {
	if !filepath.IsLocal(name) {
		return nil, errRefused
	}
	info, err := w.root.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("not found")
	}
	if err != nil {
		return nil, errRefused
	}
	return info, nil
}

// readRegular reads a regular file of at most maxFileBytes. The open never
// blocks on a FIFO swapped in after the stat.
func (w workspace) readRegular(name string) ([]byte, error) {
	f, err := w.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, errRefused
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if w.key != nil && os.SameFile(w.key, info) {
		return nil, errRefused
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, errors.New("read failed")
	}
	if len(b) > maxFileBytes {
		return nil, errors.New("file exceeds 1 MiB")
	}
	return b, nil
}

func (w workspace) readFile(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		MaxLines  int    `json:"max_lines"`
	}
	if decode(raw, &in) != nil || in.Path == "" || in.StartLine < 0 || in.MaxLines < 0 || in.MaxLines > maxLines {
		return nil, errors.New("invalid arguments")
	}
	in.StartLine = max(in.StartLine, 1)
	if in.MaxLines == 0 {
		in.MaxLines = maxLines
	}
	info, err := w.stat(in.Path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxFileBytes {
		return nil, errors.New("file exceeds 1 MiB")
	}
	b, err := w.readRegular(in.Path)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return nil, errors.New("binary file")
	}
	lines := strings.SplitAfter(string(b), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if in.StartLine > max(len(lines), 1) {
		return nil, fmt.Errorf("start_line beyond end of file (%d lines)", len(lines))
	}
	var out strings.Builder
	end, partial := in.StartLine-1, false
	for end < len(lines) && end-in.StartLine+1 < in.MaxLines && out.Len()+len(lines[end]) <= maxReadBytes {
		out.WriteString(lines[end])
		end++
	}
	if end == in.StartLine-1 && end < len(lines) { // one line longer than the cap
		out.WriteString(strings.ToValidUTF8(lines[end][:maxReadBytes], ""))
		end, partial = end+1, true
	}
	return struct {
		Content    string `json:"content"`
		StartLine  int    `json:"start_line"`
		EndLine    int    `json:"end_line"`
		TotalLines int    `json:"total_lines"`
		Truncated  bool   `json:"truncated"`
	}{out.String(), in.StartLine, end, len(lines), partial || end < len(lines)}, nil
}

type entry struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size *int64 `json:"size,omitempty"`
}

func (w workspace) listDir(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		Path string `json:"path"`
	}
	if decode(raw, &in) != nil {
		return nil, errors.New("invalid arguments")
	}
	if in.Path == "" {
		in.Path = "."
	}
	info, err := w.stat(in.Path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("not a directory")
	}
	// O_NONBLOCK|O_DIRECTORY: a FIFO swapped in after the stat neither blocks nor opens.
	f, err := w.root.OpenFile(in.Path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, errRefused
	}
	defer f.Close()
	// ponytail: when truncated, which 200 entries come back is directory order.
	list, err := f.ReadDir(maxEntries + 1)
	if err != nil && err != io.EOF {
		return nil, errors.New("read failed")
	}
	truncated := len(list) > maxEntries
	list = list[:min(len(list), maxEntries)]
	slices.SortFunc(list, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	out := make([]entry, 0, len(list))
	for _, d := range list {
		e := entry{Name: d.Name(), Type: "other"}
		switch {
		case d.Type().IsRegular():
			e.Type = "file"
			if fi, err := d.Info(); err == nil {
				size := fi.Size()
				e.Size = &size
			}
		case d.IsDir():
			e.Type = "dir"
		case d.Type()&fs.ModeSymlink != 0:
			e.Type = "symlink"
		}
		out = append(out, e)
	}
	return struct {
		Entries   []entry `json:"entries"`
		Truncated bool    `json:"truncated"`
	}{out, truncated}, nil
}

type match struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

func (w workspace) search(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		Pattern string `json:"pattern"`
		Regex   bool   `json:"regex"`
		Path    string `json:"path"`
	}
	if decode(raw, &in) != nil || in.Pattern == "" || len(in.Pattern) > maxPattern {
		return nil, errors.New("invalid arguments")
	}
	if in.Path == "" {
		in.Path = "."
	}
	hit := func(line string) bool { return strings.Contains(line, in.Pattern) }
	if in.Regex {
		re, err := regexp.Compile(in.Pattern) // RE2: linear time
		if err != nil {
			return nil, errors.New("invalid regex")
		}
		hit = re.MatchString
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	cancelled := errors.New("search timed out or was cancelled")
	if ctx.Err() != nil {
		return nil, cancelled
	}
	if _, err := w.stat(in.Path); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, cancelled
	}
	// Preserve WalkDir's treatment of a symlink at the search root.
	path := filepath.Clean(in.Path)
	info, err := w.root.Lstat(path)
	if ctx.Err() != nil {
		return nil, cancelled
	}
	if err != nil {
		return nil, errRefused
	}
	matches := []match{}
	truncated := w.walkSearch(ctx, path, info.Mode().Type(), func(p string) bool {
		b, err := w.readRegular(p)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			return true
		}
		lineNo := 0
		for line := range strings.SplitSeq(string(b), "\n") {
			if ctx.Err() != nil {
				return false
			}
			lineNo++
			if !hit(line) {
				continue
			}
			if len(matches) == maxMatches {
				return false
			}
			if len(line) > maxLineText {
				line = strings.ToValidUTF8(line[:maxLineText], "")
			}
			matches = append(matches, match{p, lineNo, line})
		}
		return true
	})
	if ctx.Err() != nil {
		return nil, cancelled
	}
	return struct {
		Matches   []match `json:"matches"`
		Truncated bool    `json:"truncated"`
	}{matches, truncated}, nil
}

func (w workspace) walkSearch(ctx context.Context, path string, mode fs.FileMode, visitFile func(string) bool) (truncated bool) {
	type candidate struct {
		path string
		mode fs.FileMode
	}
	// ponytail: traversal uses directory order and a bounded queue rather
	// than reading and sorting whole directories. A cutoff is visible.
	pending := []candidate{{path, mode}}
	remaining := maxSearchEntries
	for len(pending) > 0 && ctx.Err() == nil {
		item := pending[0]
		pending = pending[1:]
		switch {
		case item.mode.IsRegular():
			if !visitFile(item.path) {
				return true
			}
		case item.mode.IsDir() && filepath.Base(item.path) != ".git" && !truncated:
			f, err := w.root.OpenFile(item.path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
			if err != nil {
				continue
			}
			for ctx.Err() == nil {
				entries, err := f.ReadDir(min(64, remaining+1))
				for _, entry := range entries {
					if remaining == 0 {
						truncated = true
						break
					}
					remaining--
					pending = append(pending, candidate{filepath.Join(item.path, entry.Name()), entry.Type()})
				}
				if err != nil || len(entries) == 0 || truncated {
					break
				}
			}
			f.Close()
		}
	}
	return truncated
}
