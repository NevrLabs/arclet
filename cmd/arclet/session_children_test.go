package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestSubagentSessionCLIList(t *testing.T) {
	dsn := registryDB(t)
	ctx := t.Context()
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	defer pool.Close()
	e := &engine.Engine{Pool: pool}
	stepMust(t, e.CreateSession(ctx, "parent"))
	// Seed the storage shape only when testing older code without migration 17.
	_, err = pool.Exec(ctx, `ALTER TABLE arclet_core.session ADD COLUMN IF NOT EXISTS parent_id text`)
	stepMust(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO arclet_core.session(id,parent_id) VALUES ('child','parent')`)
	stepMust(t, err)
	registryGateway(t, dsn)
	var out bytes.Buffer
	stepMust(t, run(ctx, []string{"sessions"}, strings.NewReader(""), &out))
	if want := "child\tparent=parent\nparent\n"; out.String() != want {
		t.Fatalf("arclet sessions = %q, want lineage in %q", out.String(), want)
	}
}
