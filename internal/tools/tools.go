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
)

const (
	maxFileBytes = 1 << 20  // largest file read or searched
	maxReadBytes = 16 << 10 // content returned by one read_file
	maxLines     = 2000
	maxEntries   = 200
	maxMatches   = 100
	maxLineText  = 200
	maxPattern   = 256
)

var searchTimeout = 5 * time.Second

var errRefused = errors.New("path refused: it must stay inside the workspace")

// ReadOnly returns read_file, list_dir and search confined to root. It
// refuses a root that contains home, so the tools can never read the
// install's keys.
func ReadOnly(root, home string) (map[string]engine.Tool, error) {
	bad := errors.New("ARCLET_WORKSPACE must be an absolute directory that does not contain ARCLET_HOME")
	if !filepath.IsAbs(root) {
		return nil, bad
	}
	dir, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, bad
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, bad
	}
	if home != "" {
		h, err := filepath.EvalSymlinks(home)
		if err != nil {
			return nil, bad
		}
		if rel, err := filepath.Rel(dir, h); err != nil || filepath.IsLocal(rel) {
			return nil, bad
		}
	}
	w := workspace(dir)
	tool := func(desc, schema string, run func(context.Context, json.RawMessage) (any, error)) engine.Tool {
		return engine.Tool{Version: 1, Replay: "safe", Description: desc, Schema: json.RawMessage(schema),
			Run: func(ctx context.Context, args json.RawMessage, _ string) (any, error) { return run(ctx, args) }}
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
	}, nil
}

type workspace string

func decode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("invalid arguments")
	}
	return nil
}

// open resolves name inside the workspace. os.Root refuses ".." and
// symlinks that leave the root; IsLocal refuses absolute paths up front.
func (w workspace) open(name string) (*os.Root, fs.FileInfo, error) {
	if !filepath.IsLocal(name) {
		return nil, nil, errRefused
	}
	root, err := os.OpenRoot(string(w))
	if err != nil {
		return nil, nil, errors.New("workspace unavailable")
	}
	info, err := root.Stat(name)
	if err != nil {
		root.Close()
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, errors.New("not found")
		}
		return nil, nil, errRefused
	}
	return root, info, nil
}

// readRegular reads a regular file of at most maxFileBytes. The open never
// blocks on a FIFO swapped in after the stat.
func readRegular(root *os.Root, name string) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errRefused
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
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
	root, info, err := w.open(in.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxFileBytes {
		return nil, errors.New("file exceeds 1 MiB")
	}
	b, err := readRegular(root, in.Path)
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
	root, info, err := w.open(in.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if !info.IsDir() {
		return nil, errors.New("not a directory")
	}
	// O_NONBLOCK|O_DIRECTORY: a FIFO swapped in after the stat neither blocks nor opens.
	f, err := root.OpenFile(in.Path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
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
	root, _, err := w.open(in.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	errFull := errors.New("full")
	matches := []match{}
	// WalkDir does not follow symlinks; files are re-checked when opened.
	err = fs.WalkDir(root.FS(), filepath.ToSlash(filepath.Clean(in.Path)), func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil // unreadable entry: skip it
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := readRegular(root, p)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			return nil
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !hit(line) {
				continue
			}
			if len(matches) == maxMatches {
				return errFull
			}
			if len(line) > maxLineText {
				line = strings.ToValidUTF8(line[:maxLineText], "")
			}
			matches = append(matches, match{p, i + 1, line})
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil, errors.New("search timed out or was cancelled")
	}
	if err != nil && err != errFull {
		return nil, errors.New("search failed")
	}
	return struct {
		Matches   []match `json:"matches"`
		Truncated bool    `json:"truncated"`
	}{matches, err == errFull}, nil
}
