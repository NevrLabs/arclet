package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/openai"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5"
)

type turn struct {
	Request string `json:"request"`
	Prompt  string `json:"prompt"`
	State   string `json:"state,omitempty"`
	Text    string `json:"text,omitempty"`
	Error   string `json:"error,omitempty"`
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "acp" {
		// Let a broken stdout pipe return EPIPE so ACP can report recovery on stderr.
		brokenPipe := make(chan os.Signal, 1)
		signal.Notify(brokenPipe, syscall.SIGPIPE)
		defer signal.Stop(brokenPipe)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	usage := errors.New("usage: arclet init | serve | secrets set NAME | sessions [after] | chat [session] | history [session [request]] | tui [session] | cancel SESSION REQUEST | schedule add|list|pause|resume|rm | import hermes --from PATH [--apply] | acp")
	if len(args) > 0 && args[0] == "import" {
		return importHermes(ctx, args[1:], out)
	}
	if len(args) == 1 && args[0] == "acp" {
		client, err := gatewayClient()
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
		return runACP(ctx, client, in, out, os.Stderr)
	}
	if len(args) > 0 && args[0] == "schedule" {
		return runSchedule(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "sessions" {
		if len(args) > 2 {
			return usage
		}
		after := ""
		if len(args) == 2 {
			after = args[1]
			if !validID(after) {
				return errors.New("invalid session cursor")
			}
		}
		return listSessions(ctx, after, out)
	}
	if len(args) == 3 && args[0] == "secrets" && args[1] == "set" && validID(args[2]) {
		return databaseCommand(ctx, "secrets", args[2], in)
	}
	if len(args) == 1 && (args[0] == "init" || args[0] == "serve") {
		return databaseCommand(ctx, args[0], "", nil)
	}
	if len(args) == 0 || (args[0] != "chat" && args[0] != "history" && args[0] != "tui" && args[0] != "cancel") ||
		len(args) > 3 || (len(args) == 3 && args[0] != "history" && args[0] != "cancel") || (args[0] == "cancel" && len(args) != 3) {
		return usage
	}
	session := "default"
	if len(args) >= 2 {
		session = args[1]
	}
	if !validID(session) {
		return errors.New("session must be 1–64 letters, digits, underscores or dashes")
	}
	if len(args) == 3 && !validHistoryRequest(args[2]) {
		return errors.New("request must be 1–64 letters, digits, underscores or dashes, or hermes:<message-id>")
	}
	client, err := gatewayClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	base := "http://arclet/session/" + session
	if args[0] == "tui" {
		return runTUI(ctx, client, base, session, in, out)
	}
	if len(args) == 3 {
		var tr turn
		var err error
		if args[0] == "cancel" {
			tr, err = cancelTurn(ctx, client, base, args[2])
		} else {
			err = exchange(ctx, client, http.MethodGet, base+"/"+args[2], nil, &tr)
		}
		if err != nil {
			return err
		}
		if tr.Request != args[2] {
			return errors.New("gateway returned a different request")
		}
		if !showHermes(out, tr) {
			fmt.Fprintf(out, "You: %s\n", display(tr.Prompt))
			show(out, tr)
		}
		return nil
	}
	var history []turn
	if err := exchange(ctx, client, http.MethodGet, base, nil, &history); err != nil {
		return err
	}
	for _, tr := range history {
		if showHermes(out, tr) {
			continue
		}
		fmt.Fprintf(out, "You: %s\n", display(tr.Prompt))
		if args[0] == "chat" && !tr.terminal() && validID(tr.Request) {
			tr, err = waitTurn(ctx, client, base, tr.Request)
			if err != nil {
				return err
			}
		}
		show(out, tr)
	}
	if args[0] == "history" {
		return nil
	}
	lines := bufio.NewScanner(in)
	fmt.Fprint(out, "> ")
	for lines.Scan() {
		prompt := strings.TrimSpace(lines.Text())
		if prompt != "" {
			id := newID()
			var tr turn
			if err := exchange(ctx, client, http.MethodPost, base, &turn{Request: id, Prompt: prompt}, &tr); err != nil {
				return fmt.Errorf("submission %s: %w", id, err)
			}
			tr, err = waitTurn(ctx, client, base, id)
			if err != nil {
				return err
			}
			show(out, tr)
		}
		fmt.Fprint(out, "> ")
	}
	return lines.Err()
}

func gatewayClient() (*http.Client, error) {
	path, err := socketPath(false)
	if err != nil {
		return nil, err
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}, nil
}

const sessionPageSize = 50

func listSessions(ctx context.Context, after string, out io.Writer) error {
	client, err := gatewayClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	var ids []string
	if err := exchange(ctx, client, http.MethodGet, "http://arclet/sessions?after="+url.QueryEscape(after), nil, &ids); err != nil {
		return err
	}
	if len(ids) > sessionPageSize {
		return errors.New("gateway returned too many sessions")
	}
	for _, id := range ids {
		if !validID(id) {
			return errors.New("gateway returned an invalid session ID")
		}
	}
	for _, id := range ids {
		if _, err := fmt.Fprintln(out, id); err != nil {
			return err
		}
	}
	return nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func validID(s string) bool {
	return len(s) >= 1 && len(s) <= 64 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}

func display(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, s)
}

func (t turn) terminal() bool {
	return t.State == "done" || t.State == "faulted" || t.State == "cancelled"
}

func show(out io.Writer, t turn) {
	switch {
	case t.Error != "":
		fmt.Fprintf(out, "Arclet: error: %s\n", display(t.Error))
	case t.State == "done":
		fmt.Fprintf(out, "Arclet: %s\n", display(t.Text))
	default:
		fmt.Fprintf(out, "Arclet: %s (%s)\n", display(t.State), display(t.Request))
	}
}

func socketPath(create bool) (string, error) {
	home := os.Getenv("ARCLET_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(dir, ".arclet")
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("ARCLET_HOME must be an absolute directory")
	}
	home = filepath.Clean(home)
	if create {
		if err := os.Mkdir(home, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	info, err := os.Lstat(home)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", errors.New("ARCLET_HOME must be a private directory owned by this user (mode 0700)")
	}
	return filepath.Join(home, "gateway.sock"), nil
}

func databaseCommand(ctx context.Context, cmd, name string, in io.Reader) error {
	dsn := os.Getenv("ARCLET_DSN")
	if dsn == "" {
		return errors.New("set ARCLET_DSN to a dedicated PostgreSQL database")
	}
	lim := engine.DefaultLimits
	pool, err := engine.Connect(ctx, dsn, lim)
	if errors.Is(err, engine.ErrInsecureTransport) {
		return err
	}
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return errors.New("cannot connect to PostgreSQL")
	}
	// Live cursors count Unicode code points in PostgreSQL substr(); that
	// holds only for a UTF-8 database.
	var encoding string
	if err := pool.QueryRow(ctx, `SHOW server_encoding`).Scan(&encoding); err != nil || encoding != "UTF8" {
		return errors.New("Arclet requires a UTF8-encoded PostgreSQL database")
	}
	path, err := socketPath(cmd != "secrets")
	if err != nil {
		return err
	}
	home := filepath.Dir(path)
	if cmd == "init" {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, engine.Schema, pgx.QueryExecModeSimpleProtocol); err != nil {
				return errors.New("cannot initialize schema; use a dedicated uninitialized database")
			}
			if err := secrets.InitKey(home); err != nil {
				return err
			}
			parent, err := os.Open(filepath.Dir(home))
			if err != nil {
				return errors.New("cannot open install parent directory")
			}
			defer parent.Close()
			if err := parent.Sync(); err != nil {
				return errors.New("cannot sync install parent directory")
			}
			return nil
		}); err != nil {
			return err
		}
		return nil
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('arclet_core.task') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return errors.New("Arclet schema unavailable; initialize the database first")
	}
	// ponytail: one probe per schema block until versioned migrations (A7).
	if err := pool.QueryRow(ctx, `SELECT to_regclass('arclet_core.schedule') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return errors.New("Arclet schema predates schedules; apply the `-- lane: sched` block of internal/engine/schema.sql (docs/plans/schedules.md)")
	}
	if err := pool.QueryRow(ctx, `SELECT to_regclass('arclet_core.hermes_message') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return errors.New("Arclet schema predates the Hermes archive; apply the `-- lane: import` block of internal/engine/schema.sql (docs/plans/hermes-import.md)")
	}
	if cmd == "secrets" {
		if f, ok := in.(*os.File); ok {
			info, err := f.Stat()
			if err != nil || !privateSecretInput(info) {
				return errors.New("supply the secret on stdin from a private pipe or an owned mode-0600 file")
			}
		}
		key, err := secrets.ReadKey(home)
		if err != nil {
			return err
		}
		defer clear(key)
		token, err := secrets.ReadToken(in)
		if err != nil {
			return err
		}
		defer clear(token)
		return secrets.Set(ctx, pool, key, name, token)
	}
	client := openai.Client{Endpoint: os.Getenv("ARCLET_ENDPOINT"), Model: os.Getenv("ARCLET_MODEL")}
	if client.Endpoint == "" || strings.TrimSpace(client.Model) == "" {
		return errors.New("set ARCLET_ENDPOINT and ARCLET_MODEL")
	}
	needsCredential, err := openai.RequiresCredential(client.Endpoint)
	if err != nil {
		return err
	}
	name = os.Getenv("ARCLET_PROVIDER_SECRET")
	var model engine.Model = client
	if name != "" {
		scheme, _, _ := strings.Cut(client.Endpoint, ":")
		if strings.EqualFold(scheme, "http") && os.Getenv("ARCLET_ALLOW_PLAINTEXT_SECRET") != "1" {
			return errors.New("provider secret over loopback HTTP requires ARCLET_ALLOW_PLAINTEXT_SECRET=1; prefer HTTPS")
		}
		if !validID(name) {
			return errors.New("invalid ARCLET_PROVIDER_SECRET name")
		}
		key, err := secrets.ReadKey(home)
		if err != nil {
			return err
		}
		defer clear(key)
		if _, err := secrets.Resolve(ctx, pool, key, name); err != nil {
			return err
		}
		model = modelOpener(func(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
			token, err := secrets.Resolve(ctx, pool, key, name)
			if err != nil {
				return nil, err
			}
			call := client
			call.APIKey = token
			return call.Open(ctx, input)
		})
	} else if needsCredential {
		return errors.New("set ARCLET_PROVIDER_SECRET for a remote endpoint")
	}
	return serve(ctx, &engine.Engine{Pool: pool, Runtime: newID(), Lim: lim, Model: model})
}

func privateSecretInput(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() {
		return false
	}
	mode := info.Mode()
	return mode == 0600 || mode&os.ModeNamedPipe != 0 && (st.Nlink == 0 || mode.Perm()&0077 == 0)
}

type modelOpener func(context.Context, json.RawMessage) (io.ReadCloser, error)

func (f modelOpener) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	return f(ctx, input)
}

func serve(ctx context.Context, e *engine.Engine) error {
	path, err := socketPath(true)
	if err != nil {
		return err
	}
	var skill string
	if name := os.Getenv("ARCLET_SKILL"); name != "" {
		skill, err = readSkill(filepath.Join(filepath.Dir(path), "skills"), name)
		if err != nil {
			return err
		}
	}
	e.Skill = skill
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(path), "gateway.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("cannot acquire gateway lock; another gateway may already be running")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("gateway socket path is occupied by a non-socket")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// umask is process-wide; bind before starting gateway workers.
	mask := syscall.Umask(0077)
	ln, err := net.Listen("unix", path)
	syscall.Umask(mask)
	if err != nil {
		return err
	}
	defer ln.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /session/{session}", func(w http.ResponseWriter, r *http.Request) {
		var t turn
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
		dec.DisallowUnknownFields()
		id := r.PathValue("session")
		if !validID(id) || dec.Decode(&t) != nil || dec.Decode(new(any)) != io.EOF || !validID(t.Request) ||
			strings.TrimSpace(t.Prompt) == "" || len(t.Prompt) > engine.MaxPromptBytes || strings.ContainsRune(t.Prompt, 0) {
			http.Error(w, "invalid turn", http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(t.Request, "sched-") { // reserved for schedule occurrences
			http.Error(w, "invalid turn", http.StatusBadRequest)
			return
		}
		if err := e.CreateSession(r.Context(), id); err != nil {
			http.Error(w, "cannot create session", http.StatusServiceUnavailable)
			return
		}
		if _, err := e.SubmitTurn(r.Context(), id, t.Request, t.Prompt, skill); err != nil {
			if errors.Is(err, engine.ErrConflict) {
				http.Error(w, "request conflict", http.StatusConflict)
			} else {
				http.Error(w, "cannot admit turn", http.StatusServiceUnavailable)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(turn{Request: t.Request, State: "accepted"})
	})
	mux.HandleFunc("GET /sessions", func(w http.ResponseWriter, r *http.Request) {
		readSessions(w, r, e)
	})
	mux.HandleFunc("GET /session/{session}", func(w http.ResponseWriter, r *http.Request) {
		readTurns(w, r, e, false)
	})
	mux.HandleFunc("GET /session/{session}/{request}", func(w http.ResponseWriter, r *http.Request) {
		readTurns(w, r, e, true)
	})
	mux.HandleFunc("POST /session/{session}/{request}/cancel", func(w http.ResponseWriter, r *http.Request) {
		session, request := r.PathValue("session"), r.PathValue("request")
		if !validID(session) || !validID(request) {
			http.Error(w, "invalid identifier", http.StatusBadRequest)
			return
		}
		if err := e.Cancel(r.Context(), session, request); err != nil {
			turnReadError(w, r, err)
			return
		}
		readTurns(w, r, e, true)
	})
	mux.HandleFunc("GET /session/{session}/history/page", func(w http.ResponseWriter, r *http.Request) {
		readHistoryPage(w, r, e)
	})
	mux.HandleFunc("GET /session/{session}/{request}/live", func(w http.ResponseWriter, r *http.Request) {
		readLive(w, r, e)
	})
	addScheduleRoutes(mux, e)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	worker, cancelWorker := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		drive(worker, e)
	}()
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	err = server.Serve(ln)
	stop()
	cancelWorker()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func drive(ctx context.Context, e *engine.Engine) {
	// ponytail: one active session and a bounded polling interval; use NOTIFY
	// with a small worker pool when the preview needs concurrent sessions.
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for ctx.Err() == nil {
		if _, err := e.FireDueSchedules(ctx); err != nil {
			log.Print("schedule dispatch failed; retrying next tick")
		}
		ids, err := e.ReadySessions(ctx)
		if err == nil {
			for _, id := range ids {
				if ctx.Err() != nil {
					return
				}
				lease, err := e.Acquire(ctx, id)
				if err != nil {
					continue // a later scan retries acquisition
				}
				runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
				stopDrain := context.AfterFunc(ctx, func() {
					timer := time.AfterFunc(5*time.Second, cancelRun)
					lease.Drain()
					<-runCtx.Done()
					timer.Stop()
				})
				if err := lease.Drive(runCtx); err != nil && ctx.Err() == nil {
					log.Print("session work interrupted; eligible for recovery")
				}
				stopDrain()
				cancelRun()
				release, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = lease.Release(release)
				cancel()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func readSessions(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	after := query.Get("after")
	if err != nil || len(query["after"]) > 1 || (after != "" && !validID(after)) {
		http.Error(w, "invalid session cursor", http.StatusBadRequest)
		return
	}
	rows, err := e.Pool.Query(r.Context(), `SELECT id FROM arclet_core.session
		WHERE id > $1 AND length(id) BETWEEN 1 AND 64
		AND id COLLATE "C" !~ '[^A-Za-z0-9_-]'
		ORDER BY id LIMIT $2`, after, sessionPageSize)
	if err != nil {
		http.Error(w, "cannot list sessions", http.StatusServiceUnavailable)
		return
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		http.Error(w, "cannot list sessions", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ids)
}

const (
	turnPromptSQL = `left(coalesce(t.input->>'prompt', t.input #>> '{}'), 16384)`
	turnStateSQL  = `CASE WHEN t.result @> '{"cancelled":true}' THEN 'cancelled' ELSE t.state END`
	turnTextSQL   = `coalesce(left(t.result->>'text', 65536), '')`
)

func readTurns(w http.ResponseWriter, r *http.Request, e *engine.Engine, one bool) {
	session, request := r.PathValue("session"), r.PathValue("request")
	if !validID(session) || (one && !validHistoryRequest(request)) {
		http.Error(w, "invalid identifier", http.StatusBadRequest)
		return
	}
	rows, err := historyRows(r.Context(), e, session, request)
	if err != nil {
		http.Error(w, "cannot read session", http.StatusServiceUnavailable)
		return
	}
	turns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (turn, error) {
		var t turn
		return t, row.Scan(&t.Request, &t.Prompt, &t.State, &t.Text, &t.Error)
	})
	if err != nil {
		http.Error(w, "cannot read session", http.StatusServiceUnavailable)
		return
	}
	if one && len(turns) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if one {
		_ = json.NewEncoder(w).Encode(turns[0])
		return
	}
	for i, j := 0, len(turns)-1; i < j; i, j = i+1, j-1 {
		turns[i], turns[j] = turns[j], turns[i]
	}
	_ = json.NewEncoder(w).Encode(turns)
}

const historyPageSize = 8

type historyPage struct {
	Turns      []turn `json:"turns"`
	NextCursor string `json:"nextCursor,omitempty"`
}

// Archive source IDs sort before native task IDs, regardless of timestamps.
func parseHistoryCursor(cursor string) (native bool, id int64, ok bool) {
	if cursor == "" {
		return false, 0, true
	}
	kind, raw, _ := strings.Cut(cursor, ":")
	id, err := strconv.ParseInt(raw, 10, 64)
	return kind == "native", id, (kind == "archive" || kind == "native") && err == nil && id > 0 && strconv.FormatInt(id, 10) == raw
}

// readHistoryPage leaves the CLI's recent and exact-ID history routes intact.
func readHistoryPage(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	session := r.PathValue("session")
	query, err := url.ParseQuery(r.URL.RawQuery)
	native, after, valid := parseHistoryCursor(query.Get("after"))
	if err != nil || !validID(session) || !valid || len(query["after"]) > 1 {
		http.Error(w, "invalid session or history cursor", http.StatusBadRequest)
		return
	}
	var exists bool
	if err := e.Pool.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM arclet_core.session WHERE id=$1)`, session).Scan(&exists); err != nil {
		http.Error(w, "cannot read session", http.StatusServiceUnavailable)
		return
	}
	if !exists {
		http.NotFound(w, r)
		return
	}
	rows, err := e.Pool.Query(r.Context(), `
		(SELECT false AS native, source_id AS id, 'hermes:' || source_id, '', 'done', 'Hermes ' || role || ': ' || body, ''
		 FROM arclet_core.hermes_message WHERE session_id=$1 AND NOT $2::bool AND source_id>$3
		 ORDER BY source_id LIMIT $6)
		UNION ALL
		(SELECT true, t.id, s.request_id, `+turnPromptSQL+`, `+turnStateSQL+`, `+turnTextSQL+`,
		        left(coalesce(t.result->>'error', ''), 65536)
		 FROM arclet_core.task t JOIN arclet_core.submission s ON s.session_id=t.session_id AND s.task_id=t.id
		 WHERE t.session_id=$1 AND t.kind IN ($4, $5) AND t.id>CASE WHEN $2 THEN $3 ELSE 0 END
		 ORDER BY t.id LIMIT $6)
		ORDER BY native, id LIMIT $6`, session, native, after, engine.TurnKind, engine.MemoryKind, historyPageSize+1)
	if err != nil {
		http.Error(w, "cannot read session", http.StatusServiceUnavailable)
		return
	}
	page := historyPage{Turns: make([]turn, 0, historyPageSize)}
	var cursor string
	var t turn
	_, err = pgx.ForEachRow(rows, []any{&native, &after, &t.Request, &t.Prompt, &t.State, &t.Text, &t.Error}, func() error {
		if len(page.Turns) == historyPageSize {
			page.NextCursor = cursor
			return nil
		}
		kind := "archive"
		if native {
			kind = "native"
		}
		cursor = kind + ":" + strconv.FormatInt(after, 10)
		page.Turns = append(page.Turns, t)
		return nil
	})
	if err != nil {
		http.Error(w, "cannot read session", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

// ponytail: clients poll at a fixed interval instead of ADR P2's in-process
// push plus NOTIFY; add a server-sent stream when many clients watch at once.
const livePoll = 250 * time.Millisecond

// liveCursor keeps only the first attempt shown. On a retry, wait for the
// canonical result rather than treating the new stream as a continuation.
type liveCursor struct {
	attempt int
	text    string
	changed bool
	seen    bool
}

func (c *liveCursor) update(t liveTurn) (delta string, reset bool) {
	c.seen = true
	if c.changed {
		return "", false
	}
	if c.text != "" && c.attempt != t.Attempt {
		c.changed = true
		return "", true
	}
	c.attempt = t.Attempt
	if !t.terminal() && t.Text != "" {
		c.text += t.Text
		return t.Text, false
	}
	return "", false
}

func pollLive(ctx context.Context, client *http.Client, base, request string, c liveCursor) (liveTurn, error) {
	endpoint := fmt.Sprintf("%s/%s/live?attempt=%d&offset=%d", base, request, c.attempt, utf8.RuneCountInString(c.text))
	if c.seen {
		// ponytail: keep the cursor through a brief socket outage and lease
		// takeover; a longer outage needs explicit exact-ID recovery.
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, engine.DefaultLimits.LeaseTTL+5*time.Second)
		defer stop()
	}
	for {
		var t liveTurn
		err := exchange(ctx, client, http.MethodGet, endpoint, nil, &t)
		if err == nil {
			if t.Request != request {
				return liveTurn{}, errors.New("gateway returned a different request")
			}
			return t, nil
		}
		var network *url.Error
		if !c.seen || (!errors.As(err, &network) && !errors.Is(err, io.EOF) &&
			!errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, gatewayStatus(http.StatusServiceUnavailable))) {
			return liveTurn{}, err
		}
		if err := waitLivePoll(ctx); err != nil {
			return liveTurn{}, err
		}
	}
}

func waitLivePoll(ctx context.Context) error {
	timer := time.NewTimer(livePoll)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type liveTurn struct {
	turn
	Attempt int `json:"attempt"`
}

func turnReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
	} else {
		http.Error(w, "cannot read or settle turn", http.StatusServiceUnavailable)
	}
}

func readLive(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	session, request := r.PathValue("session"), r.PathValue("request")
	q, err := url.ParseQuery(r.URL.RawQuery)
	cursor := func(key string) int {
		if !q.Has(key) {
			return 0
		}
		n, parseErr := strconv.ParseUint(q.Get(key), 10, 31)
		if parseErr != nil || len(q[key]) != 1 {
			err = errors.New("invalid live cursor")
		}
		return int(n)
	}
	attempt, offset := cursor("attempt"), cursor("offset")
	if err != nil || offset > 65536 || (offset != 0 && attempt == 0) || !validID(session) || !validID(request) {
		http.Error(w, "invalid live cursor or identifier", http.StatusBadRequest)
		return
	}
	// One MVCC snapshot: don't read an old live row with a new task state.
	// Cursor offsets count Unicode code points, just like PostgreSQL text.
	var live liveTurn
	err = e.Pool.QueryRow(r.Context(), `SELECT s.request_id, `+turnPromptSQL+`, `+turnStateSQL+`,
		coalesce(a.attempt_no, 0), CASE WHEN t.state IN ('done','faulted') THEN `+turnTextSQL+`
		WHEN t.state='running' AND a.state='running' AND ($5=0 OR a.attempt_no=$5) THEN
			coalesce(substr(l.text, $6::int+1, least(4096, 65536-$6::int)), '')
		ELSE '' END, coalesce(t.result->>'error', '')
		FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
		LEFT JOIN LATERAL (SELECT attempt_no, state FROM arclet_core.attempt
			WHERE task_id=t.id ORDER BY attempt_no DESC LIMIT 1) a ON true
		LEFT JOIN arclet_core.live l ON l.task_id=t.id AND l.attempt_no=a.attempt_no
		WHERE s.session_id=$1 AND s.request_id=$2 AND t.kind IN ($3,$4)`,
		session, request, engine.TurnKind, engine.MemoryKind, attempt, offset).
		Scan(&live.Request, &live.Prompt, &live.State, &live.Attempt, &live.Text, &live.Error)
	if err != nil {
		turnReadError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(live)
}

func cancelTurn(ctx context.Context, client *http.Client, base, request string) (turn, error) {
	var t turn
	if err := exchange(ctx, client, http.MethodPost, base+"/"+request+"/cancel", nil, &t); err != nil {
		return turn{}, err
	}
	if t.Request != request || !t.terminal() {
		return turn{}, errors.New("gateway did not confirm the stopped turn")
	}
	return t, nil
}

func exchange(ctx context.Context, c *http.Client, method, endpoint string, in *turn, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("gateway unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return gatewayStatus(resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

type gatewayStatus int

func (s gatewayStatus) Error() string { return fmt.Sprintf("gateway returned HTTP %d", s) }

func waitTurn(ctx context.Context, client *http.Client, base, request string) (turn, error) {
	ticker := time.NewTicker(livePoll)
	defer ticker.Stop()
	for {
		var t turn
		if err := exchange(ctx, client, http.MethodGet, base+"/"+request, nil, &t); err != nil {
			return turn{}, err
		}
		if t.terminal() {
			return t, nil
		}
		select {
		case <-ctx.Done():
			return turn{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
