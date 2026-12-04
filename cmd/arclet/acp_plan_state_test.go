package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	seedPlanArgs  = `{"entries":[{"content":"Read the brief","status":"completed"},{"content":"Ship it","status":"pending","priority":"low"}]}`
	seedPlanBad   = `{"entries":[{"content":"Read the brief","status":"done"}]}`
	seedPlanText  = "committed reply"
	seedPlanRoute = "/state/plan"
)

// planHTTPFixture serves a gateway over its own pool. maxConns > 0 pins the
// pool size, so a second checkout inside one request cannot succeed.
func planHTTPFixture(t *testing.T, maxConns int) (*engine.Engine, *http.Client) {
	t.Helper()
	dsn := doctorTestDB(t, true)
	if maxConns > 0 {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += fmt.Sprintf("%spool_max_conns=%d", sep, maxConns)
	}
	pool, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	t.Setenv("ARCLET_HOME", doctorHome(t))
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
	t.Setenv("ARCLET_SKILL", "")
	e := &engine.Engine{Pool: pool, Runtime: "plan-fixture", Lim: engine.DefaultLimits,
		Model: modelOpener(func(context.Context, json.RawMessage) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(seedPlanText)), nil
		})}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, e) }()
	t.Cleanup(func() {
		cancel()
		stepMust(t, <-done)
	})
	socket, err := socketPath(false)
	stepMust(t, err)
	stepWait(t, "plan gateway socket", func() bool {
		c, err := net.Dial("unix", socket)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
	client, err := gatewayClient()
	stepMust(t, err)
	t.Cleanup(client.CloseIdleConnections)
	return e, client
}

// seedPlanChild stores one direct tool child of the seeded turn.
func seedPlanChild(t *testing.T, pool *pgxpool.Pool, session string, root int64, tool, state, result, args string) {
	t.Helper()
	ctx := t.Context()
	var id int64
	stepMust(t, pool.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id,parent_id,kind,state,input,result)
		VALUES($1,$2,'tool',$3,jsonb_build_object('tool',$4::text,'args',$5::jsonb),$6::jsonb)
		RETURNING id`, session, root, state, tool, args, result).Scan(&id))
	_, err := pool.Exec(ctx, `INSERT INTO arclet_core.attempt(task_id,attempt_no,runtime_id,lease_generation,state)
		VALUES($1,1,'seed',0,'done')`, id)
	stepMust(t, err)
}

// seedPlanTurn stores one committed root turn plus optional accepted children.
func seedPlanTurn(t *testing.T, pool *pgxpool.Pool, session, request string, children ...[2]string) {
	t.Helper()
	seedPlanRoot(t, pool, session, request, func(root int64) {
		for _, child := range children {
			seedPlanChild(t, pool, session, root, child[0], "done", `{"ok":true}`, child[1])
		}
	})
}

// seedPlanRoot stores the session and its committed root turn, then lets the
// caller seed children.
func seedPlanRoot(t *testing.T, pool *pgxpool.Pool, session, request string, children func(root int64)) int64 {
	t.Helper()
	ctx := t.Context()
	_, err := pool.Exec(ctx, `INSERT INTO arclet_core.session(id) VALUES($1)`, session)
	stepMust(t, err)
	var root int64
	stepMust(t, pool.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id,kind,state,input,result)
		VALUES($1,'turn','done',jsonb_build_object('prompt','seed'),jsonb_build_object('text',$2::text))
		RETURNING id`, session, seedPlanText).Scan(&root))
	_, err = pool.Exec(ctx, `INSERT INTO arclet_core.submission(session_id,request_id,payload_hash,task_id)
		VALUES($1,$2,sha256('seed'),$3)`, session, request, root)
	stepMust(t, err)
	children(root)
	return root
}

func planOf(t *testing.T, client *http.Client, session string) []engine.PlanEntry {
	t.Helper()
	var reply struct {
		Entries []engine.PlanEntry `json:"entries"`
	}
	stepMust(t, exchange(t.Context(), client, http.MethodGet,
		"http://arclet/session/"+session+seedPlanRoute, nil, &reply))
	return reply.Entries
}

// A legal request ID "plan" must keep its exact-turn routes; the plan read
// lives on its own path.
func TestACPPlanRouteKeepsExactTurn(t *testing.T) {
	e, client := planHTTPFixture(t, 0)
	seedPlanTurn(t, e.Pool, "s", "plan", [2]string{"update_plan", seedPlanArgs})

	var exact turn
	stepMust(t, exchange(t.Context(), client, http.MethodGet, "http://arclet/session/s/plan", nil, &exact))
	if exact.Request != "plan" || exact.State != "done" || exact.Text != seedPlanText {
		t.Fatalf("exact history for request \"plan\" = %+v", exact)
	}
	waited, err := waitTurn(t.Context(), client, "http://arclet/session/s", "plan")
	stepMust(t, err)
	if waited.State != "done" || waited.Text != seedPlanText {
		t.Fatalf("wait for request \"plan\" = %+v", waited)
	}
	got := planOf(t, client, "s")
	if len(got) != 2 || got[0].Content != "Read the brief" || got[0].Status != "completed" ||
		got[0].Priority != "medium" || got[1].Content != "Ship it" || got[1].Priority != "low" {
		t.Fatalf("plan on its own route = %+v", got)
	}
}

// /live derives the plan from its existing snapshot: one pooled connection is
// enough for a committed turn.
func TestACPPlanLiveUsesOneSnapshot(t *testing.T) {
	e, client := planHTTPFixture(t, 1)
	seedPlanTurn(t, e.Pool, "s", "live", [2]string{"update_plan", seedPlanArgs})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var live liveTurn
	stepMust(t, exchange(ctx, client, http.MethodGet, "http://arclet/session/s/live/live", nil, &live))
	if live.State != "done" || live.Text != seedPlanText {
		t.Fatalf("live turn = %+v", live)
	}
	if len(live.Plan) != 2 || live.Plan[1].Content != "Ship it" {
		t.Fatalf("live plan = %+v", live.Plan)
	}
}

// Invalid plan data is dropped without losing the turn or its reply.
func TestACPPlanDropsInvalidData(t *testing.T) {
	e, client := planHTTPFixture(t, 0)
	seedPlanTurn(t, e.Pool, "s", "bad", [2]string{"update_plan", seedPlanBad})
	if got := planOf(t, client, "s"); len(got) != 0 {
		t.Fatalf("invalid plan reached the route: %+v", got)
	}
	var live liveTurn
	stepMust(t, exchange(t.Context(), client, http.MethodGet, "http://arclet/session/s/bad/live", nil, &live))
	if live.State != "done" || live.Text != seedPlanText || len(live.Plan) != 0 {
		t.Fatalf("invalid plan damaged the live turn: %+v", live)
	}
}

// A cancelled, interrupted or unsettled child never becomes the plan, and one
// session's plan never leaks into another session or root.
func TestACPPlanIgnoresUnsettledChildren(t *testing.T) {
	e, client := planHTTPFixture(t, 0)
	seedPlanRoot(t, e.Pool, "a", "root-a", func(root int64) {
		seedPlanChild(t, e.Pool, "a", root, "update_plan", "done", `{"ok":true}`, seedPlanArgs)
		// Newer, but never settled: it must not replace the accepted plan.
		seedPlanChild(t, e.Pool, "a", root, "update_plan", "waiting", `{}`, seedPlanBad)
		seedPlanChild(t, e.Pool, "a", root, "update_plan", "done", `{"cancelled":true}`, seedPlanBad)
		seedPlanChild(t, e.Pool, "a", root, "update_plan", "faulted", `{"error":"expired"}`, seedPlanBad)
	})
	seedPlanRoot(t, e.Pool, "b", "root-b", func(root int64) {
		seedPlanChild(t, e.Pool, "b", root, "update_plan", "done", `{"cancelled":true}`, seedPlanArgs)
		seedPlanChild(t, e.Pool, "b", root, "update_plan", "faulted", `{"note":"may have partially run","interrupted":true}`, seedPlanArgs)
	})
	if got := planOf(t, client, "a"); len(got) != 2 || got[0].Content != "Read the brief" {
		t.Fatalf("session a plan = %+v", got)
	}
	if got := planOf(t, client, "b"); len(got) != 0 {
		t.Fatalf("session b plan = %+v", got)
	}
	var rootPlan, otherPlan liveTurn
	stepMust(t, exchange(t.Context(), client, http.MethodGet, "http://arclet/session/a/root-a/live", nil, &rootPlan))
	if len(rootPlan.Plan) != 2 || rootPlan.Plan[0].Content != "Read the brief" {
		t.Fatalf("live plan for root-a = %+v", rootPlan.Plan)
	}
	stepMust(t, exchange(t.Context(), client, http.MethodGet, "http://arclet/session/b/root-b/live", nil, &otherPlan))
	if len(otherPlan.Plan) != 0 {
		t.Fatalf("live plan for root-b = %+v", otherPlan.Plan)
	}
}

// The session-wide read stays independent of the exact-turn wildcard.
func TestACPPlanRouteRejectsQuery(t *testing.T) {
	e, client := planHTTPFixture(t, 0)
	seedPlanTurn(t, e.Pool, "s", "plan", [2]string{"update_plan", seedPlanArgs})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://arclet/session/s"+seedPlanRoute+"?x=1", nil)
	stepMust(t, err)
	res, err := client.Do(req)
	stepMust(t, err)
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("query on the plan route = %d", res.StatusCode)
	}
}
