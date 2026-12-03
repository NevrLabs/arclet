package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	workfs "github.com/NevrLabs/arclet/internal/workspace"
)

type workspaceAnchor struct {
	path  string
	info  os.FileInfo
	mount string
}

// WorkspacePolicy is immutable once installed. Paths supplied by ACP are only
// selectors; all ancestry and identity checks run on the gateway.
func WorkspacePolicy(raw, home string, sockets []string) (engine.WorkspaceOpen, error) {
	var anchors []workspaceAnchor
	if raw != "" {
		for _, path := range filepath.SplitList(raw) {
			dir, err := workspaceDirectory(path)
			if err != nil {
				return nil, errors.New("invalid ARCLET_WORKSPACE_ROOTS directory list")
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				return nil, errors.New("invalid ARCLET_WORKSPACE_ROOTS directory list")
			}
			info, mount, err := workspaceIdentity(root, dir)
			root.Close()
			if err != nil {
				return nil, errors.New("invalid ARCLET_WORKSPACE_ROOTS directory list")
			}
			anchors = append(anchors, workspaceAnchor{dir, info, mount})
		}
	}
	return func(path string, cwd bool) (map[string]engine.Tool, engine.WorkspaceBinding, func() error, error) {
		if cwd && workspaceGitPath(path) {
			return nil, engine.WorkspaceBinding{}, nil, engine.ErrWorkspaceRefused
		}
		dir, err := workspaceDirectory(path)
		if err != nil {
			return nil, engine.WorkspaceBinding{}, nil, err
		}
		if cwd && workspaceGitPath(dir) {
			return nil, engine.WorkspaceBinding{}, nil, engine.ErrWorkspaceRefused
		}
		if !cwd {
			return ReadOnly(dir, home, sockets...)
		}
		refusal := engine.ErrWorkspaceRefused
		for _, anchor := range anchors {
			rel, err := filepath.Rel(anchor.path, dir)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			// A matching anchor that cannot be verified is not a policy denial.
			refusal = engine.ErrWorkspaceUnverified
			parent, err := os.OpenRoot(anchor.path)
			if err != nil {
				continue
			}
			info, mount, err := workspaceIdentity(parent, anchor.path)
			var root *os.Root
			if err == nil && os.SameFile(info, anchor.info) && mount == anchor.mount {
				root, err = parent.OpenRoot(rel)
			}
			parent.Close()
			if err != nil || root == nil {
				continue
			}
			_, mount, err = workspaceIdentity(root, dir)
			if err == nil && mount == anchor.mount {
				return readOnlyRoot(root, dir, home, sockets)
			}
			root.Close()
		}
		return nil, engine.WorkspaceBinding{}, nil, refusal
	}, nil
}

func workspaceDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) || len(path) > 4096 || !utf8.ValidString(path) {
		return "", errWorkspace
	}
	dir, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", engine.ErrWorkspaceUnverified
	}
	if len(dir) > 4096 || !utf8.ValidString(dir) {
		return "", errWorkspace
	}
	return dir, nil
}

func workspaceGitPath(path string) bool {
	for part := range strings.SplitSeq(path, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

func workspaceIdentity(root *os.Root, dir string) (os.FileInfo, string, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, "", errWorkspace
	}
	defer f.Close()
	info, err := f.Stat()
	current, statErr := os.Stat(dir)
	canonical, resolveErr := filepath.EvalSymlinks(dir)
	if err != nil || statErr != nil || resolveErr != nil || canonical != dir || !os.SameFile(info, current) {
		return nil, "", errWorkspace
	}
	mount, err := workfs.MountID(f)
	return info, mount, err
}
