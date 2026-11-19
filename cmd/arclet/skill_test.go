package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadSkill(t *testing.T) {
	const name = "Demo_1"
	const header = "---\nname: Demo_1\n---\n"
	dir := t.TempDir()
	path := filepath.Join(dir, name, "SKILL.md")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label string
		text  string
		valid bool
	}{
		{"valid", header + "\n# Café\n", true},
		{"CRLF and BOM", "\ufeff---\r\nname: Demo_1\r\n--- \r\n\r\n# Skill", true},
		{"opaque frontmatter", "---\nunparsed: [\n---\n# Skill", true},
		{"size limit", header + strings.Repeat("x", 8192-len(header)), true},
		{"oversize", header + strings.Repeat("x", 8193-len(header)), false},
		{"invalid UTF-8", header + "\xff", false},
		{"NUL", header + "body\x00", false},
		{"no frontmatter", "# Skill\n", false},
		{"not an opening fence", "---inline\nname: Demo_1\n---\n# Skill", false},
		{"not a closing fence", "---\nname: Demo_1\n---extra\n# Skill", false},
		{"empty body", header + " \r\n\t", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := readSkill(dir, name)
			if tc.valid {
				if err != nil || got != tc.text {
					t.Fatalf("readSkill did not return the original text: %v", err)
				}
			} else if err == nil || got != "" {
				t.Fatal("readSkill did not reject the invalid skill")
			}
		})
	}
}

func TestReadSkillRejectsEscape(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "skills")
	outside := filepath.Join(base, "outside")
	for _, path := range []string{filepath.Join(dir, "file-link"), outside} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(outside, "SKILL.md")
	if err := os.WriteFile(target, []byte("---\nname: outside\n---\n# Skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(dir, "dir-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "file-link", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../outside", "dir-link", "file-link"} {
		if got, err := readSkill(dir, name); err == nil || got != "" {
			t.Errorf("readSkill accepted %q outside the root", name)
		}
	}
}

func TestReadSkillRejectsLinkedSkillsDirectory(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	dir := filepath.Join(outside, "demo")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\n---\n# Skill\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "skills")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if got, err := readSkill(link, "demo"); err == nil || got != "" {
		t.Fatal("readSkill followed a linked skills directory")
	}
}

func TestReadSkillRejectsNonRegular(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo", "SKILL.md")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := readSkill(dir, "demo"); err == nil || got != "" {
		t.Fatal("readSkill accepted a directory")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{dir, path} {
		rejected := make(chan bool, 1)
		go func() {
			got, err := readSkill(root, "demo")
			rejected <- err != nil && got == ""
		}()
		select {
		case ok := <-rejected:
			if !ok {
				t.Fatal("readSkill accepted a FIFO")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("readSkill blocked on a FIFO")
		}
	}
}
