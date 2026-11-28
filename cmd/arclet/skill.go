package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"
)

func readSkill(dir, name string) (string, error) {
	if engine.ValidateSkillName(name) != nil {
		return "", errors.New("invalid skill name")
	}
	if dir == "" {
		return "", errors.New("missing skills directory")
	}
	// Anchor at the private home before resolving the skills directory.
	home, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return "", errors.New("cannot open skill home")
	}
	defer home.Close()
	leaf := filepath.Base(dir)
	info, err := home.Lstat(leaf)
	if err != nil || !info.IsDir() {
		return "", errors.New("skills directory must be a real directory")
	}
	root, err := home.OpenRoot(leaf)
	if err != nil {
		return "", errors.New("cannot open skills directory")
	}
	defer root.Close()

	path := filepath.Join(name, "SKILL.md")
	info, err = root.Stat(path)
	if err != nil {
		return "", errors.New("cannot access skill file")
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("skill file is not regular")
	}
	// A regular file could be replaced by a FIFO after Stat. Open without
	// waiting for a writer and check the descriptor before reading.
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return "", errors.New("cannot open skill file")
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return "", errors.New("cannot stat skill file")
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("skill file is not regular")
	}

	data, err := io.ReadAll(io.LimitReader(f, engine.MaxSkillBytes+1))
	if err != nil {
		return "", errors.New("cannot read skill file")
	}
	if len(data) > engine.MaxSkillBytes {
		return "", errors.New("skill exceeds 8 KiB")
	}
	text := string(data)
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", errors.New("invalid skill text")
	}

	first, rest, _ := strings.Cut(strings.TrimPrefix(text, "\ufeff"), "\n")
	if strings.TrimRight(first, " \t\r") != "---" {
		return "", errors.New("skill requires YAML frontmatter")
	}
	for line := range strings.Lines(rest) {
		rest = rest[len(line):]
		if strings.TrimRight(line, " \t\r\n") == "---" {
			if strings.TrimSpace(rest) == "" {
				return "", errors.New("skill body is empty")
			}
			return text, nil
		}
	}
	return "", errors.New("skill frontmatter is not closed")
}

const (
	skillInvalid     = "skill_invalid"
	skillNotFound    = "skill_not_found"
	skillCatalogCap  = "skill_catalog_limit"
	skillUnavailable = "skill_unavailable"
	skillStale       = "not installed; pinned copy in use"
	maxCatalog       = 60
)

type skillEntry struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type skillView struct {
	Value        string       `json:"value,omitempty"`
	Skills       []skillEntry `json:"skills"`
	CatalogError string       `json:"catalog_error,omitempty"`
	Status       string       `json:"status,omitempty"`
}

type skillUpdate struct {
	Value   string `json:"value"`
	Refresh bool   `json:"refresh,omitempty"`
}

func skillValueOK(value string) bool {
	name, named := strings.CutPrefix(value, "skill:")
	return value == "off" || value == "inherit" || named && engine.ValidateSkillName(name) == nil
}

// Check the descriptor, not a pathname looked up before open.
func openCatalogFile(parent int, name string, directory bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if directory {
		flags |= unix.O_DIRECTORY
	} else {
		flags |= unix.O_NONBLOCK | unix.O_NOCTTY
	}
	fd, err := unix.Openat(parent, name, flags, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	if err != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 ||
		(directory && st.Mode&unix.S_IFMT != unix.S_IFDIR) ||
		(!directory && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1)) {
		_ = unix.Close(fd)
		return nil, errors.New(skillInvalid)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func catalogDescription(text string) (string, bool) {
	first, rest, _ := strings.Cut(text, "\n")
	if strings.TrimSuffix(first, "\r") != "---" || len(text) > engine.MaxSkillBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", false
	}
	var description string
	seen := false
	for line := range strings.Lines(rest) {
		rest = rest[len(line):]
		if strings.TrimRight(line, " 	\r\n") == "---" {
			return description, strings.TrimSpace(rest) != ""
		}
		if value, found := strings.CutPrefix(line, "description:"); found {
			description = strings.TrimSpace(value)
			if seen || len(description) > 160 || strings.ContainsFunc(description, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
				return "", false
			}
			seen = true
		}
	}
	return "", false
}

func catalogEntry(root *os.File, name string) (string, string, bool) {
	dir, err := openCatalogFile(int(root.Fd()), name, true)
	if err != nil {
		return "", "", false
	}
	defer dir.Close()
	file, err := openCatalogFile(int(dir.Fd()), "SKILL.md", false)
	if err != nil {
		return "", "", false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, engine.MaxSkillBytes+1))
	if err != nil {
		return "", "", false
	}
	text := string(data)
	description, ok := catalogDescription(text)
	return description, text, ok
}

func scanSkills(home, wanted string) (skillView, *string, bool) {
	view := skillView{Skills: []skillEntry{}}
	anchor, err := openCatalogFile(unix.AT_FDCWD, home, true)
	if err != nil {
		view.CatalogError = skillUnavailable
		return view, nil, false
	}
	defer anchor.Close()
	root, err := openCatalogFile(int(anchor.Fd()), "skills", true)
	if errors.Is(err, os.ErrNotExist) {
		return view, nil, false
	}
	if err != nil {
		view.CatalogError = skillUnavailable
		return view, nil, false
	}
	defer root.Close()
	// ponytail: refuse at entry 61 (including junk); add paging only if needed.
	names, err := root.Readdirnames(maxCatalog + 1)
	if err != nil && err != io.EOF {
		view.CatalogError = skillUnavailable
		return view, nil, false
	}
	if len(names) > maxCatalog {
		view.CatalogError = skillCatalogCap
		return view, nil, false
	}
	slices.Sort(names)
	var selected *string
	found := false
	for _, name := range names {
		found = found || name == wanted
		if engine.ValidateSkillName(name) != nil {
			continue
		}
		description, text, ok := catalogEntry(root, name)
		if !ok {
			continue
		}
		view.Skills = append(view.Skills, skillEntry{name, description})
		if name == wanted {
			selected = &text
		}
	}
	return view, selected, found
}

func skillHTTPStatus(code string) int {
	switch code {
	case skillNotFound:
		return http.StatusNotFound
	case skillCatalogCap:
		return http.StatusUnprocessableEntity
	case skillUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadRequest
	}
}

func serveSkills(w http.ResponseWriter, r *http.Request, e *engine.Engine, home string) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(code string) { http.Error(w, code, skillHTTPStatus(code)) }
	peer, _ := r.Context().Value(approvalConnKey{}).(*approvalConnection)
	if peer == nil || r.ProtoMajor != 1 || r.Method == http.MethodHead {
		refuse(skillNotFound)
		return
	}
	session := r.PathValue("session")
	if r.URL.RawQuery != "" || r.URL.ForceQuery || (r.URL.Path != "/skills" && !validID(session)) {
		refuse(skillInvalid)
		return
	}
	ctx := r.Context()
	var value string
	var view skillView
	if r.Method == http.MethodPut {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 257))
		fields, ok := engine.InputFields(raw)
		var refresh bool
		if err != nil || len(raw) > 256 || !ok || !engine.InputString(fields["value"], &value) || !skillValueOK(value) ||
			(len(fields) != 1 && (len(fields) != 2 || !inputBool(fields["refresh"], &refresh) || !refresh || !strings.HasPrefix(value, "skill:"))) {
			refuse(skillInvalid)
			return
		}
		name, named := strings.CutPrefix(value, "skill:")
		if !named {
			name = ""
		}
		var body *string
		var found bool
		view, body, found = scanSkills(home, name)
		err = e.SetSessionSkill(ctx, session, value, body, refresh)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			switch {
			case view.CatalogError != "":
				refuse(view.CatalogError)
			case found:
				refuse(skillInvalid)
			default:
				refuse(skillNotFound)
			}
			return
		case errors.Is(err, engine.ErrSkillSnapshotInvalid):
			refuse(err.Error())
			return
		case err != nil:
			refuse(skillUnavailable)
			return
		}
	} else {
		var b [1]byte
		if _, err := io.ReadFull(r.Body, b[:]); err != io.EOF {
			refuse(skillInvalid)
			return
		}
		if session != "" {
			var err error
			value, err = e.SessionSkillValue(ctx, session)
			if errors.Is(err, pgx.ErrNoRows) {
				refuse(skillNotFound)
				return
			}
			if err != nil {
				refuse(skillUnavailable)
				return
			}
		}
		view, _, _ = scanSkills(home, "")
		if session == "" && view.CatalogError != "" {
			refuse(view.CatalogError)
			return
		}
	}
	view.Value = value
	if name, named := strings.CutPrefix(value, "skill:"); named && !slices.ContainsFunc(view.Skills, func(e skillEntry) bool { return e.Name == name }) {
		view.Status = skillStale
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

func skillGateway(ctx context.Context, client *http.Client, session string, update *skillUpdate) (skillView, error) {
	endpoint := "http://arclet/skills"
	if session != "" {
		endpoint += "/session/" + session
	}
	var v skillView
	var err error
	if update == nil {
		err = exchange(ctx, client, http.MethodGet, endpoint, nil, &v)
	} else {
		err = exchangeEditor(ctx, client, http.MethodPut, endpoint, *update, &v, "", http.StatusOK)
	}
	if err != nil {
		return skillView{}, err
	}
	if v.Skills == nil || len(v.Skills) > maxCatalog || (session != "" && !skillValueOK(v.Value)) || (update != nil && v.Value != update.Value) {
		return skillView{}, errors.New("invalid skill response")
	}
	return v, nil
}

func runSkill(ctx context.Context, args []string, out io.Writer) error {
	usage := errors.New("usage: arclet skill list | show SESSION | set SESSION NAME | clear SESSION | inherit SESSION")
	if len(args) == 0 {
		return usage
	}
	var update *skillUpdate
	var session string
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return usage
		}
	case "show", "clear", "inherit", "set":
		if (args[0] == "set" && len(args) != 3) || (args[0] != "set" && len(args) != 2) {
			return usage
		}
		session = args[1]
		if !validID(session) {
			return errors.New(skillInvalid)
		}
		switch args[0] {
		case "clear":
			update = &skillUpdate{Value: "off"}
		case "inherit":
			update = &skillUpdate{Value: "inherit"}
		case "set":
			if engine.ValidateSkillName(args[2]) != nil {
				return errors.New(skillInvalid)
			}
			update = &skillUpdate{Value: "skill:" + args[2], Refresh: true}
		}
	default:
		return usage
	}
	client, err := gatewayClient()
	if err != nil {
		return errors.New(skillUnavailable)
	}
	defer client.CloseIdleConnections()
	v, err := skillGateway(ctx, client, session, update)
	if err != nil {
		switch {
		case errors.Is(err, gatewayStatus(http.StatusNotFound)):
			return errors.New(skillNotFound)
		case errors.Is(err, gatewayStatus(http.StatusBadRequest)):
			return errors.New(skillInvalid)
		case errors.Is(err, gatewayStatus(http.StatusUnprocessableEntity)):
			return errors.New(skillCatalogCap)
		case update != nil:
			return errors.New(skillUnavailable + ": change unconfirmed; read back before retrying")
		default:
			return errors.New(skillUnavailable)
		}
	}
	if session != "" {
		line := v.Value
		if v.Status != "" {
			line += " (" + display(v.Status) + ")"
		}
		if v.CatalogError != "" {
			line += " (" + display(v.CatalogError) + ")"
		}
		_, err := fmt.Fprintln(out, line)
		return err
	}
	for _, s := range v.Skills {
		line := display(s.Name)
		if s.Description != "" {
			line += "	" + display(s.Description)
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}
