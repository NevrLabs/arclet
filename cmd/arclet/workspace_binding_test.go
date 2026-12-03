package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

func TestWorkspaceBindingReadAuthority(t *testing.T) {
	ctx := t.Context()
	pool, err := engine.Connect(ctx, doctorTestDB(t, true), engine.DefaultLimits)
	stepMust(t, err)
	defer pool.Close()
	e := &engine.Engine{Pool: pool, Runtime: "workspace-binding", Lim: engine.DefaultLimits}
	clearKey, err := e.BindRedaction(ctx, make([]byte, 32))
	stepMust(t, err)
	defer clearKey()
	root, home := t.TempDir(), t.TempDir()
	key := secrets.KeyPath(home)
	stepMust(t, os.MkdirAll(filepath.Dir(key), 0700))
	stepMust(t, os.WriteFile(key, []byte("synthetic fixture\n"), 0600))
	t.Setenv("ARCLET_WORKSPACE", root)
	t.Setenv("ARCLET_WORKSPACE_ROOTS", "")
	t.Setenv("ARCLET_WORKSPACE_WRITE", "0")
	_, err = configureSessionWorkspaces(e, home)
	stepMust(t, err)

	rootInfo, err := os.Stat(root)
	stepMust(t, err)
	homeInfo, err := os.Stat(home)
	stepMust(t, err)
	keyInfo, err := os.Stat(key)
	stepMust(t, err)
	host, err := os.Hostname()
	stepMust(t, err)
	r, h := rootInfo.Sys().(*syscall.Stat_t), homeInfo.Sys().(*syscall.Stat_t)
	legacyScope := fmt.Sprintf("%q:%d:%d:%d:%d", host, r.Dev, r.Ino, h.Dev, h.Ino)

	t.Run("authority bytes", func(t *testing.T) {
		e.Model = modelOpener(func(context.Context, json.RawMessage) (io.ReadCloser, error) {
			return workspaceBindingReadCall{strings.NewReader("checking")}, nil
		})
		stepMust(t, e.CreateSession(ctx, "s"))
		id, err := e.SubmitTurn(ctx, "s", "r", "go", "")
		stepMust(t, err)
		lease, err := e.Acquire(ctx, "s")
		stepMust(t, err)
		defer lease.Release(ctx)
		stepMust(t, lease.DriveQuantum(ctx))
		var offered map[string]string
		stepMust(t, pool.QueryRow(ctx, `SELECT checkpoint->'offered' FROM arclet_core.task WHERE id=$1`, id).Scan(&offered))
		for _, name := range []string{"read_file", "list_dir", "search"} {
			tool := e.Tools[name]
			legacy, err := json.Marshal([]any{1, "safe", tool.Description, tool.Schema, legacyScope})
			stepMust(t, err)
			if want := fmt.Sprintf("%x", sha256.Sum256(legacy)); offered[name] != want {
				t.Errorf("%s authority = %q, want %q", name, offered[name], want)
			}
		}
	})
	t.Run("composed identity", func(t *testing.T) {
		b := e.Workspace
		if b.Scope != legacyScope || b.Root == nil || !os.SameFile(b.Root, rootInfo) || b.Key == nil || !os.SameFile(b.Key, keyInfo) {
			t.Fatal("read-only composition did not store its pinned workspace and key identity")
		}
	})
}

type workspaceBindingReadCall struct{ io.Reader }

func (workspaceBindingReadCall) Close() error { return nil }
func (workspaceBindingReadCall) ToolCalls() json.RawMessage {
	return json.RawMessage(`[{"id":"read","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"fixture\"}"}}]`)
}
