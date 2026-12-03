package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/tools"
	"github.com/jackc/pgx/v5/pgconn"
)

func workspaceWritesEnabled() bool {
	flag := os.Getenv("ARCLET_WORKSPACE_WRITE")
	return flag == "" || flag == "1"
}

func workspacePolicy() (root string, enabled bool, err error) {
	root, flag := os.Getenv("ARCLET_WORKSPACE"), os.Getenv("ARCLET_WORKSPACE_WRITE")
	if (flag != "" && flag != "0" && flag != "1") || (flag == "1" && root == "") {
		return root, false, errors.New("ARCLET_WORKSPACE_WRITE must be 0 or 1 and requires ARCLET_WORKSPACE when enabled")
	}
	return root, root != "" && flag != "0", nil
}

func configureWorkspace(e *engine.Engine, home, root string, enabled bool) (func(), error) {
	cfg := e.Pool.Config().ConnConfig
	var sockets []string
	addSocket := func(host string, port uint16) {
		if network, _ := pgconn.NetworkAddress(host, port); network == "unix" {
			sockets = append(sockets, host)
		}
	}
	addSocket(cfg.Host, cfg.Port)
	for _, fallback := range cfg.Fallbacks {
		addSocket(fallback.Host, fallback.Port)
	}
	set, binding, closeRoot, err := tools.ReadOnly(root, home, sockets...)
	if err != nil {
		return nil, err
	}
	e.Workspace = binding
	e.Tools = set
	if !enabled {
		return func() { closeRoot() }, nil
	}
	// Offline single-version cutover only; no rolling writer overlap.
	closeWrites, err := e.RegisterWorkspaceWrites(root, workspaceWritesEnabled, nil)
	if err != nil {
		closeRoot()
		return nil, err
	}
	return func() { closeWrites(); closeRoot() }, nil
}

func runWorkspaceUndo(ctx context.Context, args []string) error {
	if len(args) != 2 || args[0] != "undo" {
		return errors.New("usage: arclet workspace undo OP-KEY")
	}
	if os.Getenv("ARCLET_WORKSPACE_WRITE") == "0" {
		return errors.New("workspace undo requires workspace writes (ARCLET_WORKSPACE_WRITE=0)")
	}
	session, child, _ := strings.Cut(args[1], ":")
	id, err := strconv.ParseInt(child, 10, 64)
	if !validID(session) || err != nil || id <= 0 || strconv.FormatInt(id, 10) != child {
		return errors.New("invalid workspace undo operation key")
	}
	root, enabled, err := workspacePolicy()
	if err != nil {
		return err
	}
	if !enabled {
		return errors.New("workspace undo requires ARCLET_WORKSPACE")
	}
	socket, err := socketPath(false)
	if err != nil {
		return err
	}
	home := filepath.Dir(socket)
	lock, err := lockGatewayHome(home)
	if err != nil {
		return err
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := schemaCheck(ctx, pool); err != nil {
		return err
	}
	e := &engine.Engine{Pool: pool}
	closeTools, err := configureWorkspace(e, home, root, true)
	if err != nil {
		return err
	}
	defer closeTools()
	return e.UndoWorkspaceWrite(ctx, home, args[1], id)
}
