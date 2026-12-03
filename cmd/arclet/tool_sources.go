package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/tools"
	"github.com/jackc/pgx/v5"
)

const (
	toolsUsage         = "tools add NAME | tools rm NAME | tools list | tools refresh | tools allow|deny|ask|unrule SESSION PATTERN | tools rules SESSION"
	toolRefreshTimeout = 2 * time.Minute // ponytail: unmeasured, sequential source discovery
)

type toolSourceResult struct {
	Name  string `json:"name"`
	Tools int    `json:"tools"`
	Error string `json:"error,omitempty"`
}

func runTools(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	usage := errors.New("usage: arclet " + toolsUsage)
	if len(args) == 0 {
		return usage
	}
	var config []byte
	var name string
	switch args[0] {
	case "allow", "deny", "ask", "unrule", "rules":
		return runToolRules(ctx, args, out, usage)
	case "refresh", "list":
		if len(args) != 1 {
			return usage
		}
	case "add", "rm":
		if len(args) != 2 {
			return usage
		}
		name = args[1]
		if !tools.ValidMCPSourceName(name) {
			return errors.New("invalid tool source name: use 1–32 lowercase letters, digits or dashes")
		}
		if args[0] == "add" {
			var err error
			config, err = io.ReadAll(io.LimitReader(in, tools.MaxMCPConfigBytes+1))
			if err != nil {
				return errors.New("cannot read tool source config")
			}
			if err := tools.ValidateMCPConfig(name, config); err != nil {
				return err
			}
		}
	default:
		return usage
	}
	if args[0] == "refresh" {
		return refreshTools(ctx, out, false)
	}
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := schemaCheck(ctx, pool); err != nil {
		return err
	}
	switch args[0] {
	case "list":
		rows, err := pool.Query(ctx, `SELECT name, CASE WHEN config ? 'url' THEN 'http' ELSE 'stdio' END
			FROM arclet_core.tool_source ORDER BY name COLLATE "C"`)
		if err != nil {
			return errors.New("cannot list tool sources")
		}
		type source struct{ Name, Transport string }
		sources, err := pgx.CollectRows(rows, pgx.RowToStructByPos[source])
		if err != nil {
			return errors.New("cannot list tool sources")
		}
		for _, s := range sources {
			if _, err := fmt.Fprintf(out, "%s	%s\n", s.Name, s.Transport); err != nil {
				return err
			}
		}
		return nil
	case "add":
		_, err = pool.Exec(ctx, `INSERT INTO arclet_core.tool_source(name, config) VALUES ($1,$2::jsonb)
			ON CONFLICT (name) DO UPDATE SET config=excluded.config, updated_at=clock_timestamp()`, name, config)
	case "rm":
		_, err = pool.Exec(ctx, `DELETE FROM arclet_core.tool_source WHERE name=$1`, name)
	}
	if err != nil {
		return errors.New("tool source write unconfirmed")
	}
	return refreshTools(ctx, out, true)
}

func runToolRules(ctx context.Context, args []string, out io.Writer, usage error) error {
	list := args[0] == "rules"
	if list && len(args) != 2 || !list && len(args) != 3 {
		return usage
	}
	session := args[1]
	if !validID(session) {
		return errors.New("invalid session ID")
	}
	if !list && !engine.ValidToolRulePattern(args[2]) {
		return errors.New("invalid tool rule pattern: use a tool name, a prefix ending in *, or *")
	}
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := schemaCheck(ctx, pool); err != nil {
		return err
	}
	e := &engine.Engine{Pool: pool}
	if !list {
		decision := map[string]string{"allow": engine.ToolApproved, "deny": engine.ToolDenied, "ask": engine.ToolAsk}[args[0]]
		if err := e.SetSessionToolRule(ctx, session, args[2], decision); err != nil {
			if errors.Is(err, engine.ErrSessionNotFound) {
				return err
			}
			return errors.New("tool rule write unconfirmed")
		}
		return nil
	}
	rules, err := e.SessionToolRules(ctx, session)
	if err != nil {
		if errors.Is(err, engine.ErrSessionNotFound) {
			return err
		}
		return errors.New("cannot list tool rules")
	}
	for _, rule := range rules {
		if _, err := fmt.Fprintln(out, rule.Pattern, rule.Decision); err != nil {
			return err
		}
	}
	return nil
}

func refreshTools(ctx context.Context, out io.Writer, saved bool) error {
	client, err := gatewayClient()
	var results []toolSourceResult
	if err == nil {
		defer client.CloseIdleConnections()
		// Discovery is bounded per source, not by the ordinary gateway RPC timeout.
		client.Timeout = toolRefreshTimeout
		err = exchange(ctx, client, http.MethodPost, "http://arclet/tools/refresh", nil, &results)
	}
	if err != nil {
		if saved {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
				_, err := fmt.Fprintln(out, "saved; applies at next start")
				return err
			}
			return fmt.Errorf("saved; refresh unconfirmed (run arclet tools refresh): %w", err)
		}
		return err
	}
	if len(results) == 0 {
		_, err := fmt.Fprintln(out, "no tool sources")
		return err
	}
	for _, result := range results {
		if result.Error == "" {
			_, err = fmt.Fprintf(out, "%s: ok (%d tools)\n", result.Name, result.Tools)
		} else {
			_, err = fmt.Fprintf(out, "%s: %s\n", result.Name, result.Error)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type runningToolSource struct {
	config string
	peer   *tools.MCPSource
	tools  map[string]engine.Tool // nil means withdrawn, awaiting confirmed cleanup
}

type toolRegistry struct {
	gateway context.Context
	e       *engine.Engine
	resolve func(context.Context, string, string) (string, error)
	mu      sync.Mutex // ponytail: serialize whole refreshes; per-source locks only if needed
	running map[string]runningToolSource
}

func (r *toolRegistry) reconcile(ctx context.Context) ([]toolSourceResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil || r.gateway.Err() != nil {
		return nil, errors.New("tool refresh cancelled")
	}
	rows, err := r.e.Pool.Query(ctx, `SELECT name, config::text FROM arclet_core.tool_source ORDER BY name COLLATE "C"`)
	if err != nil {
		return nil, errors.New("cannot load tool sources")
	}
	type source struct{ name, config string }
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var s source
		err := row.Scan(&s.name, &s.config)
		return s, err
	})
	if err != nil {
		return nil, errors.New("cannot load tool sources")
	}
	wanted := make(map[string]string, len(sources))
	for _, s := range sources {
		wanted[s.name] = s.config
	}
	results := make(map[string]toolSourceResult, len(sources))
	next := make(map[string]engine.Tool)
	for name, active := range r.running {
		if active.tools != nil && wanted[name] == active.config {
			maps.Copy(next, active.tools)
			continue
		}
		active.peer.Withdraw()
		active.tools = nil
		r.running[name] = active
	}
	for name, active := range r.running {
		if active.tools == nil {
			if err := active.peer.Close(); err != nil {
				// Never start a replacement while the old process may still be alive.
				results[name] = toolSourceResult{Name: name, Error: err.Error()}
				continue
			}
			delete(r.running, name)
		}
	}
	for _, s := range sources {
		if _, failed := results[s.name]; failed {
			continue
		}
		if active, ok := r.running[s.name]; ok {
			results[s.name] = toolSourceResult{Name: s.name, Tools: len(active.tools)}
			continue
		}
		peer, added, err := tools.StartMCPSource(ctx, r.gateway, s.name, []byte(s.config), r.resolve)
		if err == nil {
			// Source names cannot contain '_', so aliases from different sources are disjoint.
			maps.Copy(next, added)
			if err = r.e.CheckMCPTools(next); err != nil {
				for name := range added {
					delete(next, name)
				}
				if cleanup := peer.Close(); cleanup != nil {
					err = errors.Join(err, cleanup)
				} else {
					peer = nil
				}
			}
		}
		if err != nil {
			if peer != nil {
				r.running[s.name] = runningToolSource{peer: peer}
			}
			results[s.name] = toolSourceResult{Name: s.name, Error: err.Error()}
			continue
		}
		r.running[s.name] = runningToolSource{s.config, peer, added}
		go r.watch(s.name, peer)
		results[s.name] = toolSourceResult{Name: s.name, Tools: len(added)}
	}
	if err := r.e.SetMCPTools(next); err != nil {
		return nil, err
	}
	out := make([]toolSourceResult, 0, len(results))
	for _, name := range slices.Sorted(maps.Keys(results)) {
		out = append(out, results[name])
	}
	return out, nil
}

func (r *toolRegistry) watch(name string, peer *tools.MCPSource) {
	for {
		select {
		case <-r.gateway.Done():
			return
		case <-peer.Done():
			return
		case <-peer.Changes():
			r.refreshSource(name, peer)
		}
	}
}

func (r *toolRegistry) refreshSource(name string, peer *tools.MCPSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	active := r.running[name]
	if r.gateway.Err() != nil || active.peer != peer || active.tools == nil {
		return
	}
	others := make(map[string]engine.Tool)
	for n, s := range r.running {
		if n != name {
			maps.Copy(others, s.tools)
		}
	}
	err := peer.Refresh(r.gateway, func(added map[string]engine.Tool) error {
		next := maps.Clone(others)
		maps.Copy(next, added)
		if err := r.e.SetMCPTools(next); err != nil {
			return err
		}
		active.tools = added
		r.running[name] = active
		return nil
	})
	if err != nil {
		peer.Withdraw()
		active.tools = nil
		r.running[name] = active
		log.Printf("tool source %s: %v", name, errors.Join(err, r.e.SetMCPTools(others)))
	}
}

func (r *toolRegistry) close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.e.SetMCPTools(nil)
	for _, source := range r.running {
		err = errors.Join(err, source.peer.Close())
	}
	return err
}

func (r *toolRegistry) stopAdmission() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, source := range r.running {
		source.peer.StopAdmission()
	}
}

func (r *toolRegistry) logStartup(ctx context.Context) {
	results, err := r.reconcile(ctx)
	if err != nil {
		log.Printf("tool sources: %v", err)
	}
	for _, result := range results {
		if result.Error != "" {
			log.Printf("tool source %s: %s", result.Name, result.Error)
		}
	}
}

func (r *toolRegistry) serveRefresh(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	peer, _ := req.Context().Value(approvalConnKey{}).(*approvalConnection)
	if peer == nil || req.ProtoMajor != 1 {
		http.NotFound(w, req)
		return
	}
	var body [1]byte
	if _, err := io.ReadFull(req.Body, body[:]); err != io.EOF || req.URL.RawQuery != "" || req.URL.ForceQuery {
		http.Error(w, "invalid tool refresh request", http.StatusBadRequest)
		return
	}
	deadline := time.Now().Add(toolRefreshTimeout)
	_ = http.NewResponseController(w).SetWriteDeadline(deadline)
	ctx, cancel := context.WithDeadline(req.Context(), deadline)
	defer cancel()
	results, err := r.reconcile(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(results)
}
