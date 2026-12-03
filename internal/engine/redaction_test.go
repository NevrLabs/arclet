package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/redact"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRedactUnbound(t *testing.T) {
	out, err := new(Engine).projectModelRequest(t.Context(), json.RawMessage(`{"messages":[{"content":"fixture"}]}`))
	if out != nil || err != redact.ErrUnavailable {
		t.Fatal("unbound engine did not refuse projection")
	}
}

type inventoryDeadline struct {
	remaining, attempts int
}

func (i *inventoryDeadline) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(data.SQL, "begin") || !strings.Contains(data.SQL, "read only") {
		return ctx
	}
	i.attempts++
	if i.remaining != 0 {
		i.remaining--
		// Force only this inventory transaction to time out. The caller's
		// deadline remains live and the next transaction can use the database.
		expired, cancel := context.WithDeadline(ctx, time.Unix(1, 0))
		cancel()
		return expired
	}
	return ctx
}

func (*inventoryDeadline) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRedactInventoryRetry(t *testing.T) {
	dsn := newDB(t)
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	fault := new(inventoryDeadline)
	cfg.ConnConfig.Tracer = fault
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	defer pool.Close()
	e := &Engine{Pool: pool}
	clearKey, err := e.BindRedaction(t.Context(), make([]byte, 32))
	must(t, err)
	defer clearKey()
	const raw = `{"messages":[{"content":"fixture"}]}`
	for _, n := range []int{1, 2} {
		fault.attempts, fault.remaining = 0, n
		out, err := e.projectModelRequest(t.Context(), json.RawMessage(raw))
		if fault.attempts != 2 || n == 1 && (err != nil || string(out) != raw) || n == 2 && (err != redact.ErrUnavailable || out != nil) {
			t.Errorf("%d injected deadline(s): attempts=%d, error=%v", n, fault.attempts, err)
		}
	}
}
