package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

func runWorkspaceUndo(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 2 || args[0] != "undo" && args[0] != "abandon" {
		return errors.New("usage: arclet workspace undo OP-KEY | workspace abandon OP-KEY")
	}
	if os.Getenv("ARCLET_WORKSPACE_WRITE") == "0" {
		return errors.New("workspace undo requires workspace writes (ARCLET_WORKSPACE_WRITE=0)")
	}
	session, child, _ := strings.Cut(args[1], ":")
	id, err := strconv.ParseInt(child, 10, 64)
	if !validID(session) || err != nil || id <= 0 || strconv.FormatInt(id, 10) != child {
		return errors.New("invalid workspace undo operation key")
	}
	if os.Getenv("ARCLET_WORKSPACE") == "" && os.Getenv("ARCLET_WORKSPACE_ROOTS") == "" {
		return errors.New("workspace undo requires ARCLET_WORKSPACE or ARCLET_WORKSPACE_ROOTS")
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
	enabled, err := configureSessionWorkspaces(e, home)
	if err != nil {
		return err
	}
	if !enabled {
		return errors.New("workspace undo requires workspace writes")
	}
	if args[0] == "undo" {
		return e.UndoWorkspaceWrite(ctx, home, args[1], id)
	}
	if err := e.AbandonWorkspaceWrite(ctx, home, args[1], id); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "abandoned %s: clears the block, not the effect; files already renamed stay as they are\n", args[1])
	return err
}
