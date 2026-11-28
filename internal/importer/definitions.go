package importer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/NevrLabs/arclet/internal/engine"
	"golang.org/x/sys/unix"
)

var (
	definitionLiveHome = errors.New("live_home")
	definitionPath     = errors.New("unsafe_path")
	definitionLimit    = errors.New("limit")
	definitionManifest = errors.New("invalid_manifest")
	definitionText     = errors.New("invalid_text")
	definitionIO       = errors.New("snapshot_io")
)

type DefinitionsSnapshot struct {
	Candidates []engine.DefinitionCandidate
	Skipped    int
}

// ReadDefinitions reads only an operator-prepared, stable snapshot. Paths,
// input content and OS/decoder error text never cross the reporting boundary.
func ReadDefinitions(ctx context.Context, path string) (DefinitionsSnapshot, error) {
	var s DefinitionsSnapshot
	root, err := definitionRoot(path)
	if err != nil {
		return s, err
	}
	defer root.Close()
	names, err := definitionNames(root, 64)
	if err != nil {
		return s, err
	}
	for _, name := range names {
		if definitionMarker(strings.ToLower(name)) {
			return s, definitionLiveHome
		}
	}
	const manifest = "definitions.json"
	fixed := []string{manifest, "MEMORY.md", "USER.md", "SOUL.md", "skills"}
	for _, name := range names {
		if !slices.Contains(fixed, name) {
			for _, key := range fixed {
				if strings.EqualFold(name, key) {
					return s, definitionPath
				}
			}
			s.Skipped++
		}
	}
	if !slices.Contains(names, manifest) {
		return s, definitionManifest
	}
	raw, err := definitionRead(root, manifest, 16<<10)
	if err != nil {
		return s, err
	}
	source, candidates, err := decodeDefinitionManifest(raw)
	if err != nil {
		return s, err
	}
	s.Candidates = candidates
	for _, leaf := range fixed[1:4] {
		if slices.Contains(names, leaf) {
			kind := strings.ToLower(strings.TrimSuffix(leaf, ".md"))
			if err := s.addText(root, leaf, kind, source, kind); err != nil {
				return DefinitionsSnapshot{}, err
			}
		}
	}
	if slices.Contains(names, "skills") {
		if err := s.readSkills(ctx, root, source); err != nil {
			return DefinitionsSnapshot{}, err
		}
	}
	return s, nil
}

func definitionRoot(path string) (*os.File, error) {
	if len(path) > 4096 {
		return nil, definitionLimit
	}
	if !strings.HasPrefix(path, "/") {
		return nil, definitionPath
	}
	parts := strings.Split(path[1:], "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0) {
			return nil, definitionPath
		}
		if strings.EqualFold(part, ".hermes") {
			return nil, definitionLiveHome
		}
	}
	root, err := definitionOpen(unix.AT_FDCWD, "/", unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		next, err := definitionOpen(int(root.Fd()), part, unix.O_DIRECTORY)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	if err := definitionStat(root, unix.S_IFDIR, 0077); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func definitionMarker(name string) bool {
	switch name {
	case ".hermes", "sessions", "logs", "cron", "hermes-agent", "profiles":
		return true
	}
	return strings.HasPrefix(name, "config") || strings.HasPrefix(name, ".env") || strings.HasPrefix(name, "auth") ||
		strings.HasSuffix(name, ".db") || strings.Contains(name, ".db-")
}

func definitionOpen(dir int, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	switch err {
	case nil:
		return os.NewFile(uintptr(fd), name), nil
	case unix.ELOOP, unix.ENOTDIR, unix.EACCES, unix.EPERM, unix.ENAMETOOLONG, unix.ENXIO, unix.ENODEV:
		return nil, definitionPath
	default:
		return nil, definitionIO
	}
}

func definitionStat(file *os.File, kind, forbidden uint32) error {
	var st unix.Stat_t
	if unix.Fstat(int(file.Fd()), &st) != nil {
		return definitionIO
	}
	mode := uint32(st.Mode)
	if int(st.Uid) != os.Geteuid() || mode&unix.S_IFMT != kind || mode&forbidden != 0 ||
		(kind == unix.S_IFREG && st.Nlink != 1) {
		return definitionPath
	}
	return nil
}

func definitionNames(dir *os.File, max int) ([]string, error) {
	names, err := dir.Readdirnames(max + 1)
	if err != nil && err != io.EOF {
		return nil, definitionIO
	}
	if len(names) > max {
		return nil, definitionLimit
	}
	return names, nil
}

func definitionRead(dir *os.File, name string, max int64) ([]byte, error) {
	// Don't open device nodes, sockets or FIFOs even for a pre-read check.
	var st unix.Stat_t
	if unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
		return nil, definitionIO
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, definitionPath
	}
	file, err := definitionOpen(int(dir.Fd()), name, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if err := definitionStat(file, unix.S_IFREG, 07133); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil {
		return nil, definitionIO
	}
	if int64(len(b)) > max {
		return nil, definitionLimit
	}
	return b, nil
}

func (s *DefinitionsSnapshot) addText(dir *os.File, leaf, kind, source, selector string) error {
	raw, err := definitionRead(dir, leaf, 8<<10)
	if err != nil {
		return err
	}
	c, ok := engine.NewTextDefinition(kind, source, selector, string(raw))
	if !ok {
		return definitionText
	}
	s.Candidates = append(s.Candidates, c)
	return nil
}

func (s *DefinitionsSnapshot) readSkills(ctx context.Context, root *os.File, source string) error {
	dir, err := definitionOpen(int(root.Fd()), "skills", unix.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := definitionStat(dir, unix.S_IFDIR, 0022); err != nil {
		return err
	}
	names, err := definitionNames(dir, 60)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, name := range names {
		nameErr := engine.ValidateSkillName(name)
		if nameErr != nil && nameErr != engine.ErrSkillNameTooLong {
			s.Skipped++
			continue
		}
		var st unix.Stat_t
		if unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return definitionIO
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFLNK:
			return definitionPath
		case unix.S_IFDIR:
		default:
			s.Skipped++
			continue
		}
		if nameErr == engine.ErrSkillNameTooLong {
			return definitionLimit
		}
		key := strings.ToLower(name)
		if seen[key] {
			return definitionPath
		}
		seen[key] = true
		if err := s.readSkill(ctx, dir, source, name); err != nil {
			return err
		}
	}
	return nil
}

func (s *DefinitionsSnapshot) readSkill(ctx context.Context, dir *os.File, source, name string) error {
	skill, err := definitionOpen(int(dir.Fd()), name, unix.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer skill.Close()
	if err := definitionStat(skill, unix.S_IFDIR, 0022); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return definitionIO
	}
	// Match the snapshot root's 64-name limit; sidecars count only toward the cap.
	names, err := definitionNames(skill, 64)
	if err != nil {
		return err
	}
	// Detect case aliases even on case-insensitive volumes.
	const leaf = "SKILL.md"
	found := false
	for _, name := range names {
		if strings.EqualFold(name, leaf) {
			if name != leaf || found {
				return definitionPath
			}
			found = true
		}
	}
	if !found {
		s.Skipped++
		return nil
	}
	return s.addText(skill, leaf, "skill", source, name)
}

func definitionArray(raw json.RawMessage, limit int) ([]json.RawMessage, bool) {
	var a []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &a) != nil || len(a) > limit {
		return nil, false
	}
	return a, true
}

func decodeDefinitionManifest(raw []byte) (string, []engine.DefinitionCandidate, error) {
	// D4's token-level duplicate-key pattern, via the shared exact-object and
	// strict-string readers. Required names plus arity reject case aliases too.
	fields, ok := engine.InputFields(raw)
	var source string
	if !ok || len(fields) != 6 || string(fields["version"]) != "1" || string(fields["reviewed_text"]) != "true" ||
		!engine.InputString(fields["source"], &source) || !engine.ValidDefinitionSource(source) {
		return "", nil, definitionManifest
	}
	var candidates []engine.DefinitionCandidate
	for _, kind := range []string{"provider", "mcp", "cron"} {
		key := kind
		if kind == "provider" {
			key = "providers"
		}
		items, ok := definitionArray(fields[key], 32)
		if !ok {
			return "", nil, definitionManifest
		}
		var seen [33]bool
		for _, item := range items {
			obj, ok := engine.InputFields(item)
			if !ok || len(obj) != 3 {
				return "", nil, definitionManifest
			}
			slot, err := strconv.Atoi(string(obj["slot"]))
			var shape string
			if err != nil || slot < 1 || slot > 32 || seen[slot] || !engine.InputString(obj["shape"], &shape) {
				return "", nil, definitionManifest
			}
			seen[slot] = true
			labels, ok := definitionArray(obj["omitted"], 16)
			if !ok {
				return "", nil, definitionManifest
			}
			omitted := make([]string, len(labels))
			for i, label := range labels {
				if !engine.InputString(label, &omitted[i]) {
					return "", nil, definitionManifest
				}
			}
			c, ok := engine.NewDisabledDefinition(kind, source, slot, shape, omitted)
			if !ok {
				return "", nil, definitionManifest
			}
			candidates = append(candidates, c)
		}
	}
	return source, candidates, nil
}
