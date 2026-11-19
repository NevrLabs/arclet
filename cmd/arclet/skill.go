package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
)

func readSkill(dir, name string) (string, error) {
	if !validID(name) {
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
