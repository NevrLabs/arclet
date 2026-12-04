package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/reviewtext"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

// G12 startup and ACP surface: the flag, the declarations it adds, and the
// permission card the bridge offers for a reviewed create.

type scheduleDeclRequest struct {
	Messages []struct {
		Role    string
		Content string
	}
	Tools []struct {
		Function struct{ Name string }
	}
}

// scheduleGateway starts the real startup path with a scripted model and
// returns the first request's declarations.
func scheduleGateway(t *testing.T, flag string, set bool) ([]string, json.RawMessage) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	if set {
		t.Setenv("ARCLET_SCHEDULE_TOOLS", flag)
	} else {
		unsetEnv(t, "ARCLET_SCHEDULE_TOOLS")
	}
	pool, err := engine.Connect(ctx, doctorTestDB(t, true), engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	requests := make(chan scheduleDecls, 4)
	e := &engine.Engine{Pool: pool, Runtime: newID(), Lim: engine.DefaultLimits, Tools: map[string]engine.Tool{},
		Model: modelOpener(func(_ context.Context, input json.RawMessage) (io.ReadCloser, error) {
			var req scheduleDeclRequest
			if err := json.Unmarshal(input, &req); err != nil {
				return nil, err
			}
			var raw struct{ Tools json.RawMessage }
			if err := json.Unmarshal(input, &raw); err != nil {
				return nil, err
			}
			var names []string
			for _, d := range req.Tools {
				names = append(names, d.Function.Name)
			}
			requests <- scheduleDecls{names: names, raw: raw.Tools}
			return io.NopCloser(strings.NewReader("ok")), nil
		})}
	t.Setenv("ARCLET_HOME", doctorHome(t))
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
	t.Setenv("ARCLET_SKILL", "")
	done := make(chan error, 1)
	go func() { done <- serveGateway(ctx, e, modelCatalog{}, false) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	path, err := socketPath(false)
	stepMust(t, err)
	stepWait(t, "schedule flag socket", func() bool {
		c, err := net.Dial("unix", path)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
	client, err := gatewayClient()
	stepMust(t, err)
	t.Cleanup(client.CloseIdleConnections)
	var ack struct{ Request, State string }
	stepMust(t, exchange(ctx, client, http.MethodPost, "http://arclet/session/sched-flag", &turn{Request: "r", Prompt: "hello"}, &ack))
	select {
	case req := <-requests:
		return req.names, req.raw
	case <-ctx.Done():
		t.Fatal("no model request")
		return nil, nil
	}
}

// scheduleDecls is one request's declared tool names and raw declaration array.
type scheduleDecls struct {
	names []string
	raw   json.RawMessage
}

func TestScheduleToolsBehindFlag(t *testing.T) {
	off, _ := scheduleGateway(t, "", false)
	on, _ := scheduleGateway(t, "1", true)
	for _, name := range off {
		if strings.HasPrefix(name, "schedule_") {
			t.Fatalf("schedule tool %q declared with the flag unset", name)
		}
	}
	for _, name := range []string{"schedule_create", "schedule_list", "schedule_cancel"} {
		if !slices.Contains(on, name) {
			t.Fatalf("flag declarations = %v, want %s", on, name)
		}
	}
	if len(on) != len(off)+3 {
		t.Fatalf("declarations = %d with the flag, %d without; want exactly three more: %v", len(on), len(off), on)
	}
}

// TestScheduleDeclarationsUnchangedWhenOff is REQUIRED 4: unset and "0" are
// byte-identical, and both equal a main-equivalent engine (no registration).
func TestScheduleDeclarationsUnchangedWhenOff(t *testing.T) {
	_, unset := scheduleGateway(t, "", false)
	_, zero := scheduleGateway(t, "0", true)
	if len(unset) == 0 || !bytes.Equal(unset, zero) {
		t.Fatalf("declarations differ with the flag off:\nunset %s\nzero  %s", unset, zero)
	}
	if bytes.Contains(unset, []byte("schedule_")) {
		t.Fatalf("a schedule declaration leaked with the flag off: %s", unset)
	}
	_, on := scheduleGateway(t, "1", true)
	if !bytes.Contains(on, []byte("schedule_create")) || len(on) <= len(unset) {
		t.Fatalf("the flag added no declaration: %s", on)
	}
}

func TestScheduleToolsFlagRefusesOtherValues(t *testing.T) {
	for _, value := range []string{"", "yes", "2"} {
		t.Run(value, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			t.Setenv("ARCLET_SCHEDULE_TOOLS", value)
			t.Setenv("ARCLET_HOME", doctorHome(t))
			stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
			pool, err := engine.Connect(ctx, doctorTestDB(t, true), engine.DefaultLimits)
			stepMust(t, err)
			defer pool.Close()
			done := make(chan error, 1)
			go func() { done <- serveGateway(ctx, &engine.Engine{Pool: pool}, modelCatalog{}, false) }()
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				cancel()
				<-done
				t.Fatalf("startup accepted ARCLET_SCHEDULE_TOOLS=%q", value)
			}
			if err == nil || !strings.Contains(err.Error(), "ARCLET_SCHEDULE_TOOLS must be 0 or 1") {
				t.Fatalf("ARCLET_SCHEDULE_TOOLS=%q: %v", value, err)
			}
		})
	}
}

type scheduleCalls struct{ io.Reader }

func (scheduleCalls) Close() error { return nil }
func (scheduleCalls) ToolCalls() json.RawMessage {
	args, _ := json.Marshal(map[string]string{"at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "prompt": "buy milk"})
	call, _ := json.Marshal(map[string]any{"id": "c", "type": "function",
		"function": map[string]string{"name": "schedule_create", "arguments": string(args)}})
	return json.RawMessage("[" + string(call) + "]")
}

type scheduleACP struct {
	ctx     context.Context
	client  *http.Client
	pool    *pgxpool.Pool
	session string
	peer    *acpPeer
}

// newScheduleACP starts the real gateway with the schedule tools behind the
// flag and connects a real ACP pipe.
func newScheduleACP(t *testing.T, attest bool) *scheduleACP {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	t.Setenv("ARCLET_SCHEDULE_TOOLS", "1")
	if attest {
		t.Setenv("ARCLET_ACP_WRITE_REVIEW", "1")
	} else {
		unsetEnv(t, "ARCLET_ACP_WRITE_REVIEW")
	}
	pool, err := engine.Connect(ctx, doctorTestDB(t, true), engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	e := &engine.Engine{Pool: pool, Runtime: newID(), Lim: engine.DefaultLimits, Tools: map[string]engine.Tool{},
		Model: modelOpener(func(_ context.Context, input json.RawMessage) (io.ReadCloser, error) {
			var req scheduleDeclRequest
			if err := json.Unmarshal(input, &req); err != nil {
				return nil, err
			}
			if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Role == "user" {
				return scheduleCalls{strings.NewReader("")}, nil
			}
			return io.NopCloser(strings.NewReader("tool said: " + req.Messages[len(req.Messages)-1].Content)), nil
		})}
	t.Setenv("ARCLET_HOME", doctorHome(t))
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
	t.Setenv("ARCLET_SKILL", "")
	done := make(chan error, 1)
	go func() { done <- serveGateway(ctx, e, modelCatalog{}, false) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	path, err := socketPath(false)
	stepMust(t, err)
	stepWait(t, "schedule ACP socket", func() bool {
		c, err := net.Dial("unix", path)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
	client, err := gatewayClient()
	stepMust(t, err)
	t.Cleanup(client.CloseIdleConnections)
	f := &scheduleACP{ctx: ctx, client: client, pool: pool}
	f.peer, f.session = startACP(t, ctx, client)
	return f
}

type schedulePermission struct {
	Method string          `json:"method"`
	ID     json.RawMessage `json:"id"`
	Params struct {
		Options []struct {
			Kind     string `json:"kind"`
			Name     string `json:"name"`
			OptionID string `json:"optionId"`
		}
		ToolCall struct {
			Title   string
			Content []struct {
				Content struct{ Type, Text string }
			}
		}
	}
}

// permission reads frames until the bridge offers a permission request.
func (f *scheduleACP) permission(t *testing.T) schedulePermission {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		line, err := f.peer.recv.ReadBytes('\n')
		stepMust(t, err)
		var p schedulePermission
		if json.Unmarshal(line, &p) == nil && p.Method == "session/request_permission" {
			return p
		}
	}
	t.Fatal("no permission request")
	return schedulePermission{}
}

func (f *scheduleACP) prompt(t *testing.T) {
	t.Helper()
	f.peer.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": f.session, "prompt": []map[string]string{{"type": "text", "text": "remind me"}}}})
}

// TestACPRequestPermissionForScheduleCreate is §6.7 with B2's attestation:
// Allow is offered only with ARCLET_ACP_WRITE_REVIEW=1, and the card text is
// the whole escaped argument preview.
func TestACPRequestPermissionForScheduleCreate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		attest  bool
		option  string
		options int
		rows    int
	}{
		{"allow", true, "allow_once", 2, 1},
		{"deny", true, "reject_once", 2, 0},
		{"no attestation", false, "reject_once", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScheduleACP(t, tc.attest)
			f.prompt(t)
			p := f.permission(t)
			if len(p.Params.Options) != tc.options {
				t.Fatalf("options = %d, want %d: %+v", len(p.Params.Options), tc.options, p.Params.Options)
			}
			if tc.options == 2 && (p.Params.Options[0].Kind != "allow_once" || p.Params.Options[1].Kind != "reject_once") {
				t.Fatalf("options = %+v, want allow_once then reject_once", p.Params.Options)
			}
			if tc.options == 1 && p.Params.Options[0].Kind != "reject_once" {
				t.Fatalf("unattested card offers %+v, want reject only", p.Params.Options)
			}
			var args string
			stepMust(t, f.pool.QueryRow(f.ctx, `SELECT input->'args' FROM arclet_core.task
				WHERE kind='tool' ORDER BY id DESC LIMIT 1`).Scan(&args))
			var compact bytes.Buffer
			stepMust(t, json.Compact(&compact, []byte(args)))
			want, complete := reviewtext.Escape(compact.String(), 768)
			if !complete {
				t.Fatalf("fixture args do not fit the card: %q", args)
			}
			if len(p.Params.ToolCall.Content) != 1 || p.Params.ToolCall.Content[0].Content.Text != want {
				t.Fatalf("card text = %q, want the exact argument preview %q", p.Params.ToolCall.Content, want)
			}
			// T3 renders only the title, so it repeats the header and the whole preview.
			if !strings.HasPrefix(p.Params.ToolCall.Title, "schedule_create (expires ") ||
				!strings.HasSuffix(p.Params.ToolCall.Title, "\n\n"+want) {
				t.Fatalf("card title = %q, want the header and the exact argument preview %q", p.Params.ToolCall.Title, want)
			}
			option := ""
			for _, o := range p.Params.Options {
				if o.Kind == tc.option {
					option = o.OptionID
				}
			}
			if option == "" {
				t.Fatalf("no %s option in %+v", tc.option, p.Params.Options)
			}
			f.peer.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(p.ID),
				"result": map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": option}}})
			frames := f.peer.until(3)
			if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) {
				t.Fatalf("terminal response: %s", frames[0])
			}
			var rows int
			stepMust(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.schedule`).Scan(&rows))
			if rows != tc.rows {
				t.Fatalf("schedule rows = %d, want %d", rows, tc.rows)
			}
			if tc.rows == 0 && !bytes.Contains(bytes.Join(frames, nil), []byte("approval_denied")) {
				t.Fatalf("denied turn did not report approval_denied: %q", frames)
			}
		})
	}
}
