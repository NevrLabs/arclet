package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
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
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/memory"
	"github.com/NevrLabs/arclet/internal/openai"
	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/NevrLabs/arclet/internal/tools"
	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sys/unix"
)

type turn struct {
	Request      string          `json:"request"`
	Prompt       string          `json:"prompt"`
	State        string          `json:"state,omitempty"`
	Text         string          `json:"text,omitempty"`
	Error        string          `json:"error,omitempty"`
	PartsVersion json.RawMessage `json:"parts_version,omitempty"`
	Parts        json.RawMessage `json:"parts,omitempty"`
}

func main() {
	if code, guest := sandbox.RunTestsGuest(os.Args[1:]); guest {
		os.Exit(code)
	}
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
	usage := errors.New("usage: arclet init | migrate [--plan] | serve | doctor | status | version | secrets list | secrets set NAME --origin URL | secrets rebind NAME --origin URL | sessions [after] | chat [session] | history [session [request]] | " + searchUsage + " | tui [session] | cancel SESSION REQUEST | schedule add|list|pause|resume|rm | import hermes --from PATH [--apply] | import definitions --from DIR [--apply] | memory list|show ID|rm ID|adopt|activate ID | workspace undo OP-KEY | workspace abandon OP-KEY | skill list|show SESSION|set SESSION NAME|clear SESSION|inherit SESSION | " + modelUsage + " | " + toolsUsage + " | backup --out DIR [--keep N] | restore-drill --from FILE | alerts add|list|enable|disable|remove|test|resend|attach|detach | acp | " + webUsage)
	if len(args) > 0 && args[0] == "web" {
		return runWeb(ctx, args[1:], out)
	}
	if len(args) == 1 && args[0] == "doctor" {
		return runDoctor(ctx, out)
	}
	if len(args) == 1 && args[0] == "status" {
		client, err := gatewayClient()
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
		return runStatus(ctx, client, out)
	}
	if len(args) == 1 && args[0] == "version" {
		bi, _ := debug.ReadBuildInfo()
		return runVersion(out, bi)
	}
	if len(args) > 0 && args[0] == "migrate" {
		if len(args) > 2 || (len(args) == 2 && args[1] != "--plan") {
			return usage
		}
		return migrateCommand(ctx, out, len(args) == 2)
	}
	if len(args) > 0 && args[0] == "search" {
		return runSearch(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "import" {
		if len(args) > 1 && args[1] == "definitions" {
			return importDefinitions(ctx, args[2:], out)
		}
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
	if len(args) > 0 && args[0] == "alerts" {
		return runAlerts(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "schedule" {
		return runSchedule(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "skill" {
		return runSkill(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "tools" {
		return runTools(ctx, args[1:], in, out)
	}
	if len(args) > 0 && args[0] == "model" {
		return runModel(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "memory" {
		return runStandingMemory(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "workspace" {
		return runWorkspaceUndo(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "backup" {
		return runBackup(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "restore-drill" {
		return runRestoreDrill(ctx, args[1:], out)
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
	if len(args) > 1 && args[0] == "secrets" {
		return secretsCommand(ctx, args[1:], in, out)
	}
	if len(args) == 1 && (args[0] == "init" || args[0] == "serve") {
		return databaseCommand(ctx, args[0])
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
		return errors.New("invalid request ID (expected a native request, child report, or hermes:<message-id>)")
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
		if args[0] == "chat" && !tr.terminal() && validNativeRequest(tr.Request) {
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
				var refusal *engine.InputRefusal
				if errors.As(err, &refusal) {
					if model, ok := modelRefusalForCode(refusal.Reason); ok {
						return model
					}
				}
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

type unixGatewayTransport struct{ *http.Transport }

func gatewayClient() (*http.Client, error) {
	path, err := socketPath(false)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	return &http.Client{Timeout: 10 * time.Second, Transport: &unixGatewayTransport{transport}}, nil
}

const sessionPageSize = 50

type listedSession struct {
	ID     string `json:"id"`
	Parent string `json:"parent_id,omitempty"`
	Title  string `json:"title,omitempty"`
}

func listSessions(ctx context.Context, after string, out io.Writer) error {
	client, err := gatewayClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	var sessions []listedSession
	if err := exchange(ctx, client, http.MethodGet, "http://arclet/sessions?lineage=1&after="+url.QueryEscape(after), nil, &sessions); err != nil {
		return err
	}
	if len(sessions) > sessionPageSize {
		return errors.New("gateway returned too many sessions")
	}
	for _, s := range sessions {
		if !validID(s.ID) || s.Parent != "" && !validID(s.Parent) {
			return errors.New("gateway returned an invalid session ID")
		}
	}
	for _, s := range sessions {
		line := s.ID
		if s.Parent != "" {
			line += "	parent=" + s.Parent
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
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
		if r != '\n' && r != '	' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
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

func plaintextSecretAllowed() bool {
	return os.Getenv("ARCLET_ALLOW_PLAINTEXT_SECRET") == "1"
}

func secretsCommand(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	const usage = "usage: arclet secrets list | secrets set NAME --origin URL | secrets rebind NAME --origin URL"
	list := len(args) == 1 && args[0] == "list"
	var origin secrets.ProviderOrigin
	if !list {
		if len(args) < 2 || (args[0] != "set" && args[0] != "rebind") || !validID(args[1]) {
			return errors.New(usage)
		}
		if len(args) < 4 || args[2] != "--origin" || args[3] == "" {
			return errors.New("secrets: --origin URL is required")
		}
		if len(args) != 4 {
			return errors.New(usage)
		}
		var err error
		origin, err = secrets.ParseProviderOrigin(args[3], plaintextSecretAllowed())
		if err != nil {
			return err
		}
	}
	path, err := socketPath(false)
	if err != nil {
		return err
	}
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := schemaCheck(ctx, pool); err != nil {
		return err
	}
	if list {
		return listProviderSecrets(ctx, pool, out)
	}
	if f, ok := in.(*os.File); ok {
		info, err := f.Stat()
		if err != nil || !privateSecretInput(info) {
			return errors.New("supply the secret on stdin from a private pipe or an owned mode-0600 file")
		}
	}
	key, err := secrets.ReadKey(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer clear(key)
	token, err := secrets.ReadToken(in)
	if err != nil {
		return err
	}
	defer clear(token)
	if args[0] == "rebind" {
		return secrets.Rebind(ctx, pool, key, args[1], origin, token)
	}
	return secrets.Set(ctx, pool, key, args[1], origin, token)
}

func listProviderSecrets(ctx context.Context, pool *pgxpool.Pool, out io.Writer) error {
	failure := errors.New("cannot list provider secrets")
	rows, err := pool.Query(ctx, `SELECT name, provider_origin FROM arclet_core.secrets
		WHERE octet_length(name) BETWEEN 1 AND 64 ORDER BY name COLLATE "C"`)
	if err != nil {
		return failure
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var raw *string
		if rows.Scan(&name, &raw) != nil {
			return failure
		}
		if !validID(name) {
			continue
		}
		label := "unbound"
		if raw != nil {
			// Listing reports metadata, not authority to use the secret.
			origin, err := secrets.ParseProviderOrigin(*raw, true)
			if err != nil || origin.String() != *raw {
				return failure
			}
			label = origin.String()
		}
		if _, err := fmt.Fprintln(out, name, label); err != nil {
			return failure
		}
	}
	if rows.Err() != nil {
		return failure
	}
	return nil
}

func databaseCommand(ctx context.Context, cmd string) error {
	var named bool
	if cmd == "serve" {
		var err error
		named, err = namedModelMode()
		if err != nil {
			return err
		}
	}
	var window int
	if raw, set := os.LookupEnv("ARCLET_CONTEXT_TOKENS"); cmd == "serve" && !named && set {
		n, err := strconv.Atoi(raw)
		if err != nil || strings.Trim(raw, "0123456789") != "" || n < engine.MinContextTokens || n > engine.MaxContextTokens {
			return errors.New("ARCLET_CONTEXT_TOKENS must be a decimal integer in [8192, 262144]")
		}
		window = n
	}
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if cmd != "init" {
		if err := schemaCheck(ctx, pool); err != nil {
			return err
		}
	}
	path, err := socketPath(true)
	if err != nil {
		return err
	}
	home := filepath.Dir(path)
	if cmd == "init" {
		_, err := engine.Migrate(ctx, pool, false, func() error {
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
		})
		return err
	}
	e := &engine.Engine{Pool: pool, Runtime: newID(), Lim: engine.DefaultLimits}
	var catalog modelCatalog
	if named {
		e.ModelRegistry, catalog, err = loadModelCatalog(ctx, pool, home)
		if err != nil {
			return err
		}
	} else {
		client, name, err := providerCheck()
		if err != nil {
			return err
		}
		if raw, set := os.LookupEnv("ARCLET_MODEL_INPUT_PROFILE"); set {
			fields, ok := engine.InputFields(json.RawMessage(raw))
			var profile engine.InputProfile
			if !ok || len(fields) != 6 || string(fields["version"]) != "1" ||
				!engine.InputString(fields["endpoint"], &profile.Endpoint) || !engine.InputString(fields["model"], &profile.Model) ||
				!engine.InputString(fields["wire"], &profile.Wire) || !inputBool(fields["image"], &profile.Image) ||
				!inputBool(fields["text_file"], &profile.TextFile) {
				return errors.New("invalid ARCLET_MODEL_INPUT_PROFILE")
			}
			profile.Version = engine.PartsVersion
			if !profile.Matches(client.Endpoint, client.Model) {
				return errors.New("invalid ARCLET_MODEL_INPUT_PROFILE target or wire")
			}
			if profile.Image || profile.TextFile {
				client.InputProfile = &profile
			}
		}
		var model engine.Model = client
		if name != "" {
			key, err := secrets.ReadKey(home)
			if err != nil {
				return err
			}
			defer clear(key)
			if _, err := secrets.Resolve(ctx, pool, key, name, client.Endpoint, plaintextSecretAllowed()); err != nil {
				return err
			}
			model = modelOpener(func(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
				token, err := secrets.Resolve(ctx, pool, key, name, client.Endpoint, plaintextSecretAllowed())
				if err != nil {
					return nil, err
				}
				call := client
				call.APIKey = token
				return call.Open(ctx, input)
			})
		}
		e.Model, e.ContextTokens, e.InputProfile = model, window, client.InputProfile
	}
	if _, err := configureSessionWorkspaces(e, home); err != nil {
		return err
	}
	return serveGateway(ctx, e, catalog, true)
}

// providerCheck validates the endpoint, model and credential settings shared by serve and doctor.
func providerCheck() (openai.Client, string, error) {
	client := openai.Client{Endpoint: os.Getenv("ARCLET_ENDPOINT"), Model: os.Getenv("ARCLET_MODEL")}
	if client.Endpoint == "" || strings.TrimSpace(client.Model) == "" {
		return client, "", errors.New("set ARCLET_ENDPOINT and ARCLET_MODEL")
	}
	endpoint, err := openai.ParseEndpoint(client.Endpoint)
	if err != nil {
		return client, "", err
	}
	name := os.Getenv("ARCLET_PROVIDER_SECRET")
	if name != "" {
		if !endpoint.AllowsStoredSecret(plaintextSecretAllowed()) {
			return client, "", errors.New("provider secret over loopback HTTP requires ARCLET_ALLOW_PLAINTEXT_SECRET=1; prefer HTTPS")
		}
		if !validID(name) {
			return client, "", errors.New("invalid ARCLET_PROVIDER_SECRET name")
		}
	} else if endpoint.RequiresCredential() {
		return client, "", errors.New("set ARCLET_PROVIDER_SECRET for a remote endpoint")
	}
	return client, name, nil
}

func privateSecretInput(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() {
		return false
	}
	mode := info.Mode()
	return mode == 0600 || mode&os.ModeNamedPipe != 0 && (st.Nlink == 0 || mode.Perm()&0077 == 0)
}

type inputCapabilities struct {
	Image    bool `json:"image"`
	TextFile bool `json:"text_file"`
}

func inputRefusalStatus(reason string) int {
	switch reason {
	case engine.InputInvalid, engine.ErrSkillSnapshotInvalid.Error():
		return http.StatusBadRequest
	case engine.InputTooLarge:
		return http.StatusRequestEntityTooLarge
	case engine.InputUnsupported, engine.InputWireUnsupported:
		return http.StatusUnprocessableEntity
	}
	return 0
}

func writeInputRefusal(w http.ResponseWriter, request string, refusal *engine.InputRefusal) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(inputRefusalStatus(refusal.Reason))
	_ = json.NewEncoder(w).Encode(struct {
		Request string `json:"request"`
		*engine.InputRefusal
	}{request, refusal})
}

func inputBool(raw json.RawMessage, out *bool) bool {
	switch string(raw) {
	case "true":
		*out = true
	case "false":
		*out = false
	default:
		return false
	}
	return true
}

type modelOpener func(context.Context, json.RawMessage) (io.ReadCloser, error)

func (f modelOpener) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	return f(ctx, input)
}

func runStandingMemory(ctx context.Context, args []string, out io.Writer) error {
	method, path := http.MethodGet, "/memory"
	switch {
	case len(args) == 1 && args[0] == "list":
	case len(args) == 1 && args[0] == "adopt":
		return adoptStandingMemory(ctx, out)
	case len(args) == 2 && args[0] == "activate":
		return activateStandingMemory(ctx, args[1], out)
	case len(args) == 2 && (args[0] == "show" || args[0] == "rm"):
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != args[1] {
			return errors.New("invalid memory ID")
		}
		path += "/" + args[1]
		if args[0] == "rm" {
			method = http.MethodDelete
		}
	default:
		return errors.New("usage: arclet memory list | show ID | rm ID | adopt | activate ID")
	}
	client, err := gatewayClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, method, "http://arclet"+path, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return errors.New("not_found")
	}
	if method == http.MethodDelete && res.StatusCode == http.StatusNoContent {
		return nil
	}
	if method != http.MethodGet || res.StatusCode != http.StatusOK {
		return errors.New("standing memory request unconfirmed")
	}
	var entries []engine.StandingMemoryView
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&entries); err != nil {
		return errors.New("invalid standing memory response")
	}
	if len(args) == 2 {
		if len(entries) != 1 || entries[0].ID != args[1] {
			return errors.New("invalid standing memory entry")
		}
		_, err := fmt.Fprintln(out, entries[0].Text)
		return err
	}
	for _, e := range entries {
		if _, err := fmt.Fprintf(out, "%s	%s	%d chars	%d bytes\n", e.ID, e.Kind, e.Chars, e.Bytes); err != nil {
			return err
		}
	}
	return nil
}

func adoptStandingMemory(ctx context.Context, out io.Writer) error {
	path, err := socketPath(false)
	if err != nil {
		return err
	}
	home := filepath.Dir(path)
	lock, err := lockGatewayHome(home)
	if err != nil {
		return err
	}
	defer lock.Close()
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := schemaCheck(ctx, pool); err != nil {
		return err
	}
	old, scope, err := (&engine.Engine{Pool: pool}).AdoptStandingMemory(ctx, home)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "memory scope adopted: %.12s -> %.12s\n", old, scope)
	return err
}

func activateStandingMemory(ctx context.Context, id string, out io.Writer) error {
	path, err := socketPath(false)
	if err != nil {
		return errors.New("memory activation requires a private Arclet home")
	}
	home := filepath.Dir(path)
	lock, err := lockGatewayHome(home)
	if err != nil {
		return errors.New("cannot acquire gateway lock; stop the standalone gateway before activation")
	}
	defer lock.Close()
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	receipt, err := (&engine.Engine{Pool: pool}).ActivateMemoryDefinition(ctx, home, id)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "memory activated: %d\n", receipt)
	return err
}

func serveStandingMemory(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	w.Header().Set("Cache-Control", "no-store")
	peer, _ := r.Context().Value(approvalConnKey{}).(*approvalConnection)
	if peer == nil || r.ProtoMajor != 1 || r.Method == http.MethodHead {
		http.NotFound(w, r)
		return
	}
	var body [1]byte
	if _, err := io.ReadFull(r.Body, body[:]); err != io.EOF || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "invalid standing memory request", http.StatusBadRequest)
		return
	}
	remove := r.Method == http.MethodDelete
	entries, err := e.StandingMemory(r.Context(), r.PathValue("id"), remove)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not_found", http.StatusNotFound)
	} else if err != nil {
		http.Error(w, "standing memory request unconfirmed", http.StatusServiceUnavailable)
	} else if remove {
		w.WriteHeader(http.StatusNoContent)
	} else {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(entries)
	}
}

func lockGatewayHome(home string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(home, "gateway.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("cannot acquire gateway lock; another gateway may already be running")
	}
	return lock, nil
}

func serve(ctx context.Context, e *engine.Engine, messaging ...engine.MessagingTransport) error {
	return serveGateway(ctx, e, modelCatalog{}, false, messaging...)
}

func serveGateway(ctx context.Context, e *engine.Engine, catalog modelCatalog, bindTests bool, messaging ...engine.MessagingTransport) (serveErr error) {
	var transport engine.MessagingTransport
	switch len(messaging) {
	case 0:
	case 1:
		transport = messaging[0]
	default:
		return errors.New("expected at most one messaging transport")
	}
	alertsEnabled, err := teamsAlertsSwitch()
	if err != nil {
		return err
	}
	path, err := socketPath(true)
	if err != nil {
		return err
	}
	if transport == nil && alertsEnabled {
		transport, err = newTeamsAlertsTransport(ctx, e, filepath.Dir(path))
		if err != nil {
			return err
		}
	}
	var skill string
	if name := os.Getenv("ARCLET_SKILL"); name != "" {
		skill, err = readSkill(filepath.Join(filepath.Dir(path), "skills"), name)
		if err != nil {
			return err
		}
	}
	e.Skill = skill
	lock, err := lockGatewayHome(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer lock.Close()
	if e.ModelRegistry != nil {
		if err := e.CheckNamedModelDrain(ctx); err != nil {
			if errors.Is(err, engine.ErrPinnedModelUnavailable) {
				return errors.New("ARCLET_MODELS requires draining unsettled model-bearing tasks without a frozen model_selection")
			}
			return errors.New("cannot check ARCLET_MODELS drain")
		}
	}
	if flag := os.Getenv("ARCLET_MEMORY_WRITE"); flag != "" && flag != "0" && flag != "1" {
		return errors.New("ARCLET_MEMORY_WRITE must be 0 or 1")
	}
	recall, recallSet := os.LookupEnv("ARCLET_SESSION_SEARCH")
	if recallSet && recall != "0" && recall != "1" {
		return errors.New("ARCLET_SESSION_SEARCH must be 0 or 1")
	}
	schedule, scheduleSet := os.LookupEnv("ARCLET_SCHEDULE_TOOLS")
	if scheduleSet && schedule != "0" && schedule != "1" {
		return errors.New("ARCLET_SCHEDULE_TOOLS must be 0 or 1")
	}
	if err := e.BindStandingMemory(ctx, filepath.Dir(path), func() bool { return os.Getenv("ARCLET_MEMORY_WRITE") == "1" }); err != nil {
		return err
	}
	if bindTests {
		if err := registerRunTests(ctx, e, filepath.Dir(path)); err != nil {
			return err
		}
		if err := registerShell(ctx, e, filepath.Dir(path)); err != nil {
			return err
		}
	}
	if err := e.RegisterSessionTools(func(name string) (string, bool) {
		_, body, _ := scanSkills(filepath.Dir(path), name)
		if body == nil {
			return "", false
		}
		return *body, true
	}); err != nil {
		return err
	}
	if _, exists := e.Tools[tools.UpdatePlanName]; exists {
		return errors.New("update_plan tool name collision")
	}
	e.Tools[tools.UpdatePlanName] = tools.UpdatePlan()
	if schedule == "1" {
		if err := e.RegisterScheduleTools(); err != nil {
			return err
		}
	}
	if recall == "1" {
		if _, exists := e.Tools[tools.SessionSearchName]; exists {
			return errors.New("session_search tool name collision")
		}
		scope, search, err := e.BindHistorySearch(filepath.Dir(path))
		if err != nil {
			return err
		}
		e.Tools[tools.SessionSearchName] = tools.SessionSearch(scope, search)
	}
	if err := registerWebFetch(e); err != nil {
		return err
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
	key, err := secrets.ReadKey(filepath.Dir(path))
	if err != nil {
		return err
	}
	clearRedaction, err := e.BindRedaction(ctx, key)
	clear(key)
	if err != nil {
		return err
	}
	defer clearRedaction()
	registryCtx, stopRegistry := context.WithCancel(ctx)
	registry := toolRegistry{
		gateway: registryCtx, e: e, running: make(map[string]runningToolSource),
		resolve: func(ctx context.Context, name, endpoint string) (string, error) {
			key, err := secrets.ReadKey(filepath.Dir(path))
			if err != nil {
				return "", err
			}
			defer clear(key)
			return secrets.Resolve(ctx, e.Pool, key, name, endpoint, plaintextSecretAllowed())
		},
	}
	defer func() {
		stopRegistry()
		serveErr = errors.Join(serveErr, registry.close())
	}()
	registry.logStartup(registryCtx)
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
	mux.HandleFunc("POST /tools/refresh", registry.serveRefresh)
	for _, pattern := range []string{"GET /skills", "GET /skills/session/{session}", "PUT /skills/session/{session}"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { serveSkills(w, r, e, filepath.Dir(path)) })
	}
	if len(catalog.Providers) != 0 {
		for _, pattern := range []string{"GET /models", "GET /models/session/{session}", "PUT /models/session/{session}"} {
			mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { serveModels(w, r, e, catalog) })
		}
	}
	for _, pattern := range []string{"GET /memory", "GET /memory/{id}", "DELETE /memory/{id}"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { serveStandingMemory(w, r, e) })
	}
	var editors editorAdmissions
	var submissions pendingSubmissions
	e.EditorReady = editors.ready
	e.EditorDeclarationCurrent = editors.declarationCurrent
	e.EditorRelay = editors.armAndWait
	defer func() {
		e.EditorReady = nil
		e.EditorDeclarationCurrent = nil
		e.EditorRelay = nil
	}()
	// Display hint only. Each new structured insert checks the active profile.
	mux.HandleFunc("GET /model/input-capabilities", func(w http.ResponseWriter, r *http.Request) {
		var hint inputCapabilities
		if p := e.InputProfile; p != nil && p.Matches(p.Endpoint, p.Model) {
			hint = inputCapabilities{p.Image, p.TextFile}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if len(catalog.Providers) != 0 {
			w.Header().Set(modelPickerHeader, "1")
		}
		_ = json.NewEncoder(w).Encode(hint)
	})
	for _, pattern := range []string{"GET /session/{session}/approval-mode", "PUT /session/{session}/approval-mode"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { serveApprovalMode(e, w, r) })
	}
	mux.HandleFunc("POST /session/{session}/workspace", serveSessionWorkspace(e, false))
	mux.HandleFunc("POST /session/{session}/workspace/check", serveSessionWorkspace(e, true))
	mux.HandleFunc("POST /session/{session}", func(w http.ResponseWriter, r *http.Request) {
		deadline := time.Now().Add(editorAdmissionWindow)
		var raw json.RawMessage
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
		id := r.PathValue("session")
		if err := dec.Decode(&raw); err != nil || dec.Decode(new(any)) != io.EOF || !validID(id) {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeInputRefusal(w, "", &engine.InputRefusal{Reason: engine.InputTooLarge})
			} else {
				http.Error(w, "invalid turn", http.StatusBadRequest)
			}
			return
		}
		var t turn
		shape := json.NewDecoder(strings.NewReader(string(raw)))
		shape.DisallowUnknownFields()
		shapeErr := shape.Decode(&t)
		structured := t.PartsVersion != nil || t.Parts != nil
		if !validID(t.Request) {
			http.Error(w, "invalid turn", http.StatusBadRequest)
			return
		}
		if structured {
			fields, ok := engine.InputFields(raw)
			var request string
			if !ok || len(fields) != 3 || !engine.InputString(fields["request"], &request) || fields["parts_version"] == nil || fields["parts"] == nil {
				writeInputRefusal(w, t.Request, &engine.InputRefusal{Reason: engine.InputInvalid})
				return
			}
		} else if shapeErr != nil || strings.TrimSpace(t.Prompt) == "" || len(t.Prompt) > engine.MaxPromptBytes || strings.ContainsRune(t.Prompt, 0) {
			http.Error(w, "invalid turn", http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(t.Request, "sched-") || strings.HasPrefix(t.Request, "msg-") {
			http.Error(w, "invalid turn", http.StatusBadRequest)
			return
		}
		token, valid := readEditorToken(r.Header)
		if !valid {
			http.Error(w, "invalid turn", http.StatusBadRequest)
			return
		}
		key := editorAdmissionKey{id, t.Request}
		defer submissions.begin(key)()
		var staged *editorAdmission
		accepted := false
		if token != "" && engine.PromptKind(t.Prompt) == engine.TurnKind {
			staged = editors.stage(key, token, deadline)
			if staged != nil {
				defer func() {
					if !accepted {
						editors.discard(key, staged)
					}
				}()
			}
		}
		if err := e.CreateSession(r.Context(), id); err != nil {
			http.Error(w, "cannot create session", http.StatusServiceUnavailable)
			return
		}
		var candidate func(int64)
		if staged != nil {
			candidate = func(root int64) { editors.bind(key, staged, root) }
		}
		var root int64
		var inserted bool
		var err error
		if structured {
			root, inserted, err = e.SubmitPartsWithCandidate(r.Context(), id, t.Request, t.PartsVersion, t.Parts, skill, candidate)
		} else {
			root, inserted, err = e.SubmitTurnWithCandidate(r.Context(), id, t.Request, t.Prompt, skill, candidate)
		}
		if err != nil {
			var refusal *engine.InputRefusal
			if errors.As(err, &refusal) {
				writeInputRefusal(w, t.Request, refusal)
			} else if errors.Is(err, engine.ErrSkillSnapshotInvalid) {
				writeInputRefusal(w, t.Request, &engine.InputRefusal{Reason: engine.ErrSkillSnapshotInvalid.Error()})
			} else if refusal, ok := modelChoiceRefusal(err); ok {
				writeModelJSON(w, http.StatusUnprocessableEntity, struct {
					Request string `json:"request"`
					modelRefusal
				}{t.Request, refusal})
			} else if errors.Is(err, engine.ErrConflict) {
				http.Error(w, "request conflict", http.StatusConflict)
			} else {
				http.Error(w, "cannot admit turn", http.StatusServiceUnavailable)
			}
			return
		}
		grant := staged != nil && inserted && r.Context().Err() == nil && editors.committed(key, staged, root)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		err = json.NewEncoder(w).Encode(struct {
			turn
			EditorAccepted bool `json:"editorAccepted,omitempty"`
		}{turn: turn{Request: t.Request, State: "accepted"}, EditorAccepted: grant})
		accepted = grant && err == nil
	})
	mux.HandleFunc("GET /sessions", func(w http.ResponseWriter, r *http.Request) {
		readSessions(w, r, e)
	})
	start := time.Now()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeStatus(w, r, e, start)
	})
	mux.HandleFunc("GET /session/{session}", func(w http.ResponseWriter, r *http.Request) {
		readTurns(w, r, e, false)
	})
	mux.HandleFunc("GET /session/{session}/status", func(w http.ResponseWriter, r *http.Request) {
		readSessionStatus(w, r, e)
	})
	mux.HandleFunc("GET /session/{session}/{request}", func(w http.ResponseWriter, r *http.Request) {
		readTurns(w, r, e, true)
	})
	mux.HandleFunc("POST /session/{session}/{request}/cancel", func(w http.ResponseWriter, r *http.Request) {
		session, request := r.PathValue("session"), r.PathValue("request")
		if !validID(session) || !validNativeRequest(request) {
			http.Error(w, "invalid identifier", http.StatusBadRequest)
			return
		}
		// Leave headroom under the HTTP write deadline for an unconfirmed reply.
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		if err := submissions.wait(ctx, editorAdmissionKey{session, request}); err != nil {
			turnReadError(w, r, err)
			return
		}
		if err := e.Cancel(ctx, session, request); err != nil {
			turnReadError(w, r, err)
			return
		}
		readTurns(w, r.WithContext(ctx), e, true)
	})
	mux.HandleFunc("GET /session/{session}/history/page", func(w http.ResponseWriter, r *http.Request) {
		readHistoryPage(w, r, e)
	})
	mux.HandleFunc("GET /session/{session}/state/plan", func(w http.ResponseWriter, r *http.Request) {
		readSessionPlan(w, r, e)
	})
	mux.HandleFunc("GET /session/{session}/{request}/live", func(w http.ResponseWriter, r *http.Request) {
		readLive(w, r, e, nil)
	})
	mux.HandleFunc("POST /session/{session}/{request}/live", func(w http.ResponseWriter, r *http.Request) {
		readLive(w, r, e, &editors)
	})
	mux.HandleFunc("POST /session/{session}/{request}/editor/revoke", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		key := editorAdmissionKey{r.PathValue("session"), r.PathValue("request")}
		token, valid := readEditorToken(r.Header)
		var body [1]byte
		_, err := io.ReadFull(r.Body, body[:])
		if !validID(key.session) || !validID(key.request) || !valid || r.URL.RawQuery != "" || r.URL.ForceQuery || err != io.EOF {
			http.Error(w, "invalid editor revoke request", http.StatusBadRequest)
			return
		}
		if token == "" || !editors.revoke(key, token) {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /session/{session}/{request}/editor/result/{call}", editors.postResult)
	mux.HandleFunc("POST /session/{session}/approval/open", func(w http.ResponseWriter, r *http.Request) {
		openApproval(w, r, e)
	})
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		mux.HandleFunc(method+" /session/{session}/{request}/approval", func(w http.ResponseWriter, r *http.Request) {
			serveApproval(w, r, e)
		})
	}
	addScheduleRoutes(mux, e)
	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }, ConnContext: approvalConnContext,
	}
	worker, cancelWorker := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		drive(worker, e, transport)
	}()
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	err = server.Serve(ln)
	stop()
	stopRegistry()
	cancelWorker()
	registry.stopAdmission()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

type approvalConnKey struct{}

// Approval routes allow HTTP/1 only; the server serializes requests on the
// socket. This binding can neither move to another socket nor be replaced.
type approvalConnection struct{ session, sender string }

func approvalConnContext(ctx context.Context, conn net.Conn) context.Context {
	c, ok := conn.(*net.UnixConn)
	if !ok {
		return ctx
	}
	var level, opt int
	switch runtime.GOOS {
	case "darwin":
		level, opt = 0, 1 // SOL_LOCAL, LOCAL_PEERCRED
	case "linux":
		// ponytail: use the Linux amd64/arm64 socket ABI; add other ABIs when qualified.
		if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
			return ctx
		}
		level, opt = unix.SOL_SOCKET, 17 // SO_PEERCRED
	default:
		return ctx
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return ctx
	}
	var cred uint64
	var optErr error
	// Both kernels support reading the first eight bytes of their credential
	// struct: version (Darwin) or pid (Linux), then the effective uid.
	if err := raw.Control(func(fd uintptr) {
		cred, optErr = unix.GetsockoptUint64(int(fd), level, opt)
	}); err != nil || optErr != nil {
		return ctx
	}
	var prefix [8]byte
	binary.NativeEndian.PutUint64(prefix[:], cred)
	first, uid := binary.NativeEndian.Uint32(prefix[:4]), binary.NativeEndian.Uint32(prefix[4:])
	if uid != uint32(os.Geteuid()) || (runtime.GOOS == "darwin" && first != 0) || (runtime.GOOS == "linux" && first == 0) {
		return ctx
	}
	return context.WithValue(ctx, approvalConnKey{}, &approvalConnection{sender: fmt.Sprintf("local-unix:uid:%d", uid)})
}

func openApproval(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	w.Header().Set("Cache-Control", "no-store")
	peer, _ := r.Context().Value(approvalConnKey{}).(*approvalConnection)
	if peer == nil || r.ProtoMajor != 1 {
		http.NotFound(w, r)
		return
	}
	if peer.session != "" {
		http.Error(w, "approval connection already bound", http.StatusConflict)
		return
	}
	session := r.PathValue("session")
	var body [1]byte
	if _, err := io.ReadFull(r.Body, body[:]); err != io.EOF || !validID(session) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "invalid approval open", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var found bool
	if err := e.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.session WHERE id=$1)`, session).Scan(&found); err != nil {
		http.Error(w, "approval open unconfirmed", http.StatusServiceUnavailable)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	peer.session = session
	w.WriteHeader(http.StatusNoContent)
}

const approvalBodyLimit = 4096
const approvalResponseLimit = 64 << 10

const (
	approvalAllow = "allow_once"
	approvalDeny  = "reject_once"
)

type approvalAnswer struct {
	Task   string `json:"task_id"`
	Wait   int    `json:"wait_id"`
	Bind   string `json:"bind"`
	Option string `json:"option,omitempty"`
}

type approvalView struct {
	approvalAnswer
	Request  string          `json:"request_id"`
	Deadline time.Time       `json:"deadline"`
	Review   json.RawMessage `json:"review"`
}

func (a approvalAnswer) taskID() int64 {
	id, err := strconv.ParseInt(a.Task, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != a.Task || a.Wait <= 0 || a.Wait > 1<<31-1 ||
		len(a.Bind) != 64 || strings.Trim(a.Bind, "0123456789abcdef") != "" {
		return 0
	}
	return id
}

func serveApproval(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	w.Header().Set("Cache-Control", "no-store")
	peer, _ := r.Context().Value(approvalConnKey{}).(*approvalConnection)
	if peer == nil || r.ProtoMajor != 1 || peer.session == "" || peer.session != r.PathValue("session") || r.Method == http.MethodHead {
		http.NotFound(w, r)
		return
	}
	request := r.PathValue("request")
	if !validNativeRequest(request) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "invalid approval request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if r.Method == http.MethodGet {
		raw, err := e.PendingApproval(ctx, peer.session, request)
		if err != nil {
			http.Error(w, "cannot read approval", http.StatusServiceUnavailable)
			return
		}
		if raw == nil {
			http.NotFound(w, r)
			return
		}
		// Project only the display fields, never forward the checkpoint JSON.
		var d struct {
			Task     int64           `json:"task_id"`
			Wait     int             `json:"wait_id"`
			Bind     string          `json:"bind"`
			Deadline time.Time       `json:"deadline"`
			Review   json.RawMessage `json:"review"`
		}
		if json.Unmarshal(raw, &d) != nil {
			http.Error(w, "cannot read approval", http.StatusServiceUnavailable)
			return
		}
		var review workspace.WriteReview
		var mem memory.MemoryReview
		var call engine.ToolCallReview
		var projection any
		if json.Unmarshal(d.Review, &review) == nil && review.Valid() {
			projection = review
		} else if json.Unmarshal(d.Review, &mem) == nil && mem.Valid() {
			projection = mem
		} else if json.Unmarshal(d.Review, &call) == nil && call.Valid() {
			projection = call
		} else {
			var inert map[string]string
			if json.Unmarshal(d.Review, &inert) != nil || len(inert) != 2 {
				http.Error(w, "cannot read approval", http.StatusServiceUnavailable)
				return
			}
			projection = inert
		}
		display, err := json.Marshal(projection)
		if err != nil {
			http.Error(w, "cannot read approval", http.StatusServiceUnavailable)
			return
		}
		body, err := json.Marshal(approvalView{
			approvalAnswer: approvalAnswer{Task: strconv.FormatInt(d.Task, 10), Wait: d.Wait, Bind: d.Bind},
			Request:        request, Deadline: d.Deadline, Review: display,
		})
		if err != nil || len(body)+1 > approvalResponseLimit {
			http.Error(w, "cannot read approval", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(append(body, '\n'))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, approvalBodyLimit))
	fields := acpEditorObject(body)
	var a approvalAnswer
	if err != nil || len(fields) != 4 || fields["task_id"] == nil || fields["wait_id"] == nil || fields["bind"] == nil || fields["option"] == nil ||
		json.Unmarshal(body, &a) != nil || (a.Option != approvalAllow && a.Option != approvalDeny) {
		http.Error(w, "invalid approval decision", http.StatusBadRequest)
		return
	}
	task := a.taskID()
	if task == 0 {
		http.Error(w, "invalid approval decision", http.StatusBadRequest)
		return
	}
	status, err := e.Signal(ctx, peer.session, request, peer.sender, task, a.Wait, "approval/v1", a.Bind, a.Option)
	switch {
	case err != nil:
		http.Error(w, "approval decision unconfirmed", http.StatusServiceUnavailable)
	case status == engine.NotFound:
		http.NotFound(w, r)
	case status == engine.Closed || status == engine.Rejected:
		http.Error(w, "approval decision refused", http.StatusConflict)
	case status == engine.Delivered || status == engine.Duplicate:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]engine.SignalStatus{"status": status})
	default:
		http.Error(w, "approval decision unconfirmed", http.StatusServiceUnavailable)
	}
}

const driveTick = 250 * time.Millisecond

func drive(ctx context.Context, e *engine.Engine, transport engine.MessagingTransport) {
	const workers = 2
	var wg sync.WaitGroup
	defer wg.Wait()
	poll := func(pass func() error, failed string) {
		wg.Go(func() {
			tick := time.NewTicker(driveTick)
			defer tick.Stop()
			for ctx.Err() == nil {
				if err := pass(); err != nil && ctx.Err() == nil {
					log.Print(failed)
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		})
	}
	poll(func() error { return e.RecoverLeases(ctx) }, "lease recovery failed; retrying next tick")
	poll(func() error { _, err := e.FireDueSchedules(ctx); return err }, "schedule dispatch failed; retrying next tick")
	if transport != nil {
		poll(func() error { return e.DispatchMessaging(ctx, transport) }, "messaging dispatch interrupted; eligible for recovery")
	}

	jobs, done := make(chan string), make(chan string, workers)
	defer close(jobs)
	for range workers {
		wg.Go(func() {
			for id := range jobs {
				driveSession(ctx, e, id)
				done <- id // enough room even if the dispatcher is shutting down
			}
		})
	}

	// ponytail: poll for discovery; add a coalesced NOTIFY hint only if idle
	// query cost or pickup latency warrants it. Polling still handles timers.
	tick := time.NewTicker(driveTick)
	defer tick.Stop()
	active := make(map[string]struct{}, workers)
	var page []string
	var after *string
	scan := true
	for ctx.Err() == nil {
		if len(active) < workers && len(page) == 0 && scan {
			ids, err := e.ReadySessionPage(ctx, after)
			if err == nil {
				page = ids
				if len(page) == 0 {
					after = nil // wrap only after reaching the end
				}
			}
			scan = len(page) != 0 // don't spin on an empty scan or a DB error
		}
		var id string
		var dispatch chan<- string
		if len(active) < workers && len(page) > 0 {
			id = page[0]
			if _, busy := active[id]; busy {
				after, page = &id, page[1:]
				continue
			}
			dispatch = jobs
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			scan = true
		case id := <-done:
			delete(active, id)
		case dispatch <- id:
			active[id] = struct{}{}
			after, page = &id, page[1:]
		}
	}
}

func driveSession(ctx context.Context, e *engine.Engine, id string) {
	lease, err := e.Acquire(ctx, id)
	if err != nil {
		return // a later round retries acquisition
	}
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	drained := make(chan struct{})
	stopDrain := context.AfterFunc(ctx, func() {
		defer close(drained)
		timer := time.AfterFunc(5*time.Second, cancelRun)
		defer timer.Stop()
		lease.Drain()
		<-runCtx.Done()
	})
	if ctx.Err() == nil {
		if err := lease.DriveQuantum(runCtx); err != nil && ctx.Err() == nil {
			log.Print("session work interrupted; eligible for recovery")
		}
	}
	cancelRun()
	if !stopDrain() {
		<-drained
	}
	release, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = lease.Release(release)
}

func readSessions(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	after := query.Get("after")
	if err != nil || len(query["after"]) > 1 || (after != "" && !validID(after)) {
		http.Error(w, "invalid session cursor", http.StatusBadRequest)
		return
	}
	rows, err := e.Pool.Query(r.Context(), `SELECT s.id, coalesce(s.parent_id,''),
		coalesce((SELECT left(coalesce(t.input->>'prompt', t.input #>> '{}', t.input->'parts'->0->>'text'), 4096)
			FROM arclet_core.task t
			WHERE t.session_id = s.id AND t.kind = 'turn' AND t.parent_id IS NULL
			ORDER BY t.id LIMIT 1), '')
		FROM arclet_core.session s
		WHERE s.id > $1 AND length(s.id) BETWEEN 1 AND 64
		AND s.id COLLATE "C" !~ '[^A-Za-z0-9_-]'
		ORDER BY s.id LIMIT $2`, after, sessionPageSize)
	if err != nil {
		http.Error(w, "cannot list sessions", http.StatusServiceUnavailable)
		return
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[listedSession])
	if err != nil {
		http.Error(w, "cannot list sessions", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if query.Get("lineage") == "1" {
		_ = json.NewEncoder(w).Encode(sessions)
		return
	}
	ids := make([]string, len(sessions))
	for i, s := range sessions {
		ids[i] = s.ID
	}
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

const compactedHistoryView = "compacted"

type historyPage struct {
	Turns      []turn `json:"turns"`
	NextCursor string `json:"nextCursor,omitempty"`
	Revision   *int64 `json:"revision,omitempty"`
	Summary    string `json:"summary,omitempty"`
}

func historyCursorForView(cursor string, compacted bool) (revision *int64, native bool, id int64, ok bool) {
	if compacted && cursor != "" {
		prefix, tail, _ := strings.Cut(cursor, ":")
		raw, key, _ := strings.Cut(tail, ":")
		rev, err := strconv.ParseInt(raw, 10, 64)
		if prefix != "context" || err != nil || rev < 0 || strconv.FormatInt(rev, 10) != raw || key == "" {
			return nil, false, 0, false
		}
		revision, cursor = &rev, key
	}
	native, id, ok = parseHistoryCursor(cursor)
	return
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
	view := query.Get("view")
	compacted := view == compactedHistoryView
	pin, native, after, valid := historyCursorForView(query.Get("after"), compacted)
	if err != nil || !validID(session) || !valid || len(query["after"]) > 1 ||
		len(query["view"]) > 1 || len(query["view"]) == 1 && !compacted {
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
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	page := historyPage{Turns: make([]turn, 0, historyPageSize)}
	read := e.Pool.Query
	var tx pgx.Tx
	var archive, coveredNative []int64
	if compacted {
		ctx, cancel := context.WithTimeout(r.Context(), e.Lim.TxTimeout)
		defer cancel()
		r = r.WithContext(ctx)
		tx, err = e.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			http.Error(w, "cannot read compacted history", http.StatusServiceUnavailable)
			return
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		var revision int64
		revision, page.Summary, archive, coveredNative, err = engine.ReadCompactedHistory(r.Context(), tx, session, pin)
		if err != nil {
			http.Error(w, "cannot verify compacted history", http.StatusServiceUnavailable)
			return
		}
		page.Revision = &revision
		if pin != nil {
			page.Summary = ""
		}
		read = tx.Query
	}
	rows, err := read(r.Context(), `
		(SELECT false AS native, source_id AS id, 'hermes:' || source_id, '', 'done', 'Hermes ' || role || ': ' || body, '', NULL::jsonb
		 FROM arclet_core.hermes_message WHERE session_id=$1 AND NOT $2::bool AND source_id>$3
		 AND NOT coalesce(source_id=ANY($7::bigint[]), false)
		 ORDER BY source_id LIMIT $6)
		UNION ALL
		(SELECT true, t.id, s.request_id, `+turnPromptSQL+`, `+turnStateSQL+`, `+turnTextSQL+`,
		        left(coalesce(t.result->>'error', ''), 65536), `+engine.StructuredTurnSQL+`
		 FROM arclet_core.task t JOIN arclet_core.submission s ON s.session_id=t.session_id AND s.task_id=t.id
		 WHERE t.session_id=$1 AND t.kind IN ($4, $5) AND t.id>CASE WHEN $2 THEN $3 ELSE 0 END
		 AND NOT coalesce(t.id=ANY($8::bigint[]), false)
		 ORDER BY t.id LIMIT $6)
		ORDER BY native, id LIMIT $6`, session, native, after, engine.TurnKind, engine.MemoryKind, historyPageSize+1, archive, coveredNative)
	if err != nil {
		http.Error(w, "cannot read session", http.StatusServiceUnavailable)
		return
	}
	var cursor string
	var t turn
	var structured json.RawMessage
	_, err = pgx.ForEachRow(rows, []any{&native, &after, &t.Request, &t.Prompt, &t.State, &t.Text, &t.Error, &structured}, func() error {
		if len(page.Turns) == historyPageSize {
			page.NextCursor = cursor
			return nil
		}
		kind := "archive"
		if native {
			kind = "native"
		}
		cursor = kind + ":" + strconv.FormatInt(after, 10)
		if page.Revision != nil {
			cursor = fmt.Sprintf("context:%d:%s", *page.Revision, cursor)
		}
		t.Parts, t.PartsVersion = nil, nil
		if structured != nil {
			parts, err := engine.ReadInputParts(structured)
			if err != nil {
				return err
			}
			t.Parts, err = json.Marshal(parts)
			if err != nil {
				return err
			}
			t.Prompt, t.PartsVersion = "", json.RawMessage("1")
		}
		page.Turns = append(page.Turns, t)
		return nil
	})
	if err != nil {
		http.Error(w, "cannot read session", http.StatusServiceUnavailable)
		return
	}
	if tx != nil && tx.Commit(r.Context()) != nil {
		http.Error(w, "cannot confirm compacted history", http.StatusServiceUnavailable)
		return
	}
	body, err := json.Marshal(page)
	if err != nil || len(body)+1 >= gatewayBodyLimit {
		http.Error(w, "cannot encode session history page", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(body, '\n'))
}

// readSessionPlan serves the latest accepted plan. It is read-only: the plan
// itself lives in the durable tool ledger of the session.
func readSessionPlan(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	session := r.PathValue("session")
	if !validID(session) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "invalid session plan request", http.StatusBadRequest)
		return
	}
	entries, err := e.SessionPlan(r.Context(), session)
	if err != nil {
		http.Error(w, "cannot read session plan", http.StatusServiceUnavailable)
		return
	}
	if entries == nil {
		entries = []engine.PlanEntry{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Entries []engine.PlanEntry `json:"entries"`
	}{entries})
}

// ponytail: clients poll at a fixed interval instead of in-process push plus
// NOTIFY; add a server-sent stream when many clients watch at once.
const livePoll = 250 * time.Millisecond

// liveCursor pages the current model step. If a step we showed is retried,
// wait for the canonical result rather than appending a different draft.
type liveCursor struct {
	step    int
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
	if c.text != "" && (t.Retried || (c.step == t.Step && c.attempt != t.Attempt)) {
		c.changed = true
		return "", true
	}
	if c.step != t.Step {
		c.text = ""
	}
	c.step, c.attempt = t.Step, t.Attempt
	if !t.terminal() && t.Text != "" {
		c.text += t.Text
		return t.Text, false
	}
	return "", false
}

func (c liveCursor) endpoint(base, request string) string {
	return fmt.Sprintf("%s/%s/live?attempt=%d&offset=%d", base, request, c.attempt, utf8.RuneCountInString(c.text))
}

func pollLive(ctx context.Context, client *http.Client, base, request string, c liveCursor) (liveTurn, error) {
	endpoint := c.endpoint(base, request)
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

type contextSample struct {
	ID       int64  `json:"id"`
	Used     int64  `json:"used"`
	Size     int64  `json:"size"`
	Stage    string `json:"stage"`
	Revision int64  `json:"revision,omitempty"`
}

type liveTurn struct {
	turn
	Step    int                `json:"step"`
	Attempt int                `json:"attempt"`
	Retried bool               `json:"retried,omitempty"`
	Tools   []engine.ToolCard  `json:"tools,omitempty"`
	Plan    []engine.PlanEntry `json:"plan,omitempty"`
	Context []contextSample    `json:"context,omitempty"`
}

func turnReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
	} else {
		http.Error(w, "cannot read or settle turn", http.StatusServiceUnavailable)
	}
}

func readLive(w http.ResponseWriter, r *http.Request, e *engine.Engine, editors *editorAdmissions) {
	if editors != nil {
		w.Header().Set("Cache-Control", "no-store")
	}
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
	if err != nil || offset > 65536 || (offset != 0 && attempt == 0) || !validID(session) || !validNativeRequest(request) {
		http.Error(w, "invalid live cursor or identifier", http.StatusBadRequest)
		return
	}
	key := editorAdmissionKey{session, request}
	var holder *editorAdmission
	if editors != nil {
		token, valid := readEditorToken(r.Header)
		var body [1]byte
		_, bodyErr := io.ReadFull(r.Body, body[:])
		if !valid || bodyErr != io.EOF || len(q) != len(q["attempt"])+len(q["offset"]) {
			http.Error(w, "invalid live request", http.StatusBadRequest)
			return
		}
		if token != "" {
			holder = editors.holder(key, token)
		}
		if holder == nil {
			http.NotFound(w, r)
			return
		}
	}
	// One MVCC snapshot: don't read an old live row with a new task state.
	// The checkpoint counts completed tool-requesting model steps, not the
	// intervening task phases. Check the caller's attempt too: a poll can
	// miss an entire retry if it completed and advanced the model step.
	// Cursor offsets count Unicode code points, just like PostgreSQL text.
	ctx := r.Context()
	tx, err := e.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		turnReadError(w, r, err)
		return
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var live liveTurn
	var root, contextBudget int64
	err = tx.QueryRow(ctx, `SELECT t.id, s.request_id, `+turnPromptSQL+`, `+turnStateSQL+`,
		coalesce((t.checkpoint->>'steps')::int, 0), coalesce(a.attempt_no, 0),
		coalesce(a.attempt_no, 0) > $5 AND EXISTS (SELECT 1 FROM arclet_core.attempt p
			WHERE p.task_id=t.id AND p.attempt_no=$5 AND p.state IN ('interrupted','drained')),
		CASE WHEN t.state IN ('done','faulted') THEN `+turnTextSQL+`
		WHEN t.state='running' AND a.state='running' AND ($5=0 OR a.attempt_no=$5) THEN
			coalesce(substr(l.text, $6::int+1, least(4096, 65536-$6::int)), '')
		ELSE '' END, coalesce(t.result->>'error', ''), CASE WHEN jsonb_typeof(t.input)='object' THEN coalesce((t.input#>>'{context_budget,tokens}')::bigint, 0) ELSE 0 END
		FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
		LEFT JOIN LATERAL (SELECT attempt_no, state FROM arclet_core.attempt
			WHERE task_id=t.id ORDER BY attempt_no DESC LIMIT 1) a ON true
		LEFT JOIN arclet_core.live l ON l.task_id=t.id AND l.attempt_no=a.attempt_no
		WHERE s.session_id=$1 AND s.request_id=$2 AND t.session_id=s.session_id AND t.parent_id IS NULL AND t.kind IN ($3,$4)`,
		session, request, engine.TurnKind, engine.MemoryKind, attempt, offset).
		Scan(&root, &live.Request, &live.Prompt, &live.State, &live.Step, &live.Attempt, &live.Retried, &live.Text, &live.Error, &contextBudget)
	if err != nil {
		turnReadError(w, r, err)
		return
	}
	contextRows, err := tx.Query(ctx, `SELECT id, disposition, revision, after_estimate
		FROM arclet_core.context_event
		WHERE session_id=$1 AND root_task_id=$2 AND disposition IN ('context_estimated','compacted')
		ORDER BY id`, session, root)
	if err == nil {
		var initial int
		for err == nil && contextRows.Next() {
			var sample contextSample
			var disposition string
			var revision, after *int64
			if scanErr := contextRows.Scan(&sample.ID, &disposition, &revision, &after); scanErr != nil {
				err = scanErr
				break
			}
			if after == nil || *after < 0 || contextBudget < engine.MinContextTokens || contextBudget > engine.MaxContextTokens {
				err = errors.New("invalid context estimate receipt")
				continue
			}
			sample.Used, sample.Size = *after, contextBudget
			switch disposition {
			case "context_estimated":
				initial++
				if revision != nil {
					err = errors.New("invalid admitted context estimate receipt")
				}
				sample.Stage = "admitted"
			case "compacted":
				if revision == nil || *revision <= 0 {
					err = errors.New("invalid compacted context estimate receipt")
				} else {
					sample.Stage, sample.Revision = "compacted", *revision
				}
			}
			if initial > 1 {
				err = errors.New("duplicate initial context estimate receipt")
			}
			live.Context = append(live.Context, sample)
		}
		contextRows.Close()
		if err == nil {
			err = contextRows.Err()
		}
		if err == nil && len(live.Context) > 33 {
			err = errors.New("context estimate receipt limit exceeded")
		}
	}
	if err == nil {
		live.Tools, live.Plan, err = e.ReadToolCards(ctx, tx, session, request, root, os.Getenv("ARCLET_ACP_DIFFS") != "0")
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		turnReadError(w, r, err)
		return
	}
	body, err := encodeToolCardLive(&live, holder != nil)
	if err != nil {
		turnReadError(w, r, err)
		return
	}
	if len(live.Tools) != 0 {
		w.Header().Set("Cache-Control", "no-store")
	}
	if holder != nil {
		if live.terminal() || r.Context().Err() != nil || !editors.confirm(key, holder, root) {
			http.NotFound(w, r)
			return
		}
		body, err := editors.take(r.Context(), key, holder, live)
		if err != nil {
			turnReadError(w, r, err)
			return
		}
		if body != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body) // An uncertain write never restores the handoff.
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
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
	return exchangeEditor(ctx, c, method, endpoint, in, out, "", 0)
}

const gatewayBodyLimit = 8 << 20

func exchangeEditor(ctx context.Context, c *http.Client, method, endpoint string, in any, out any, token string, status int) error {
	var body io.Reader
	if t, isTurn := in.(*turn); isTurn && t == nil {
		in = nil
	}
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
	if token != "" {
		req.Header.Set(editorTokenHeader, token)
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("gateway unavailable: %w", err)
	}
	defer resp.Body.Close()
	if status != 0 && resp.StatusCode != status || status == 0 && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		if t, ok := in.(*turn); ok && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) {
			fields, valid := readInputReply(resp.Body)
			if valid {
				if refusal := readModelAdmissionRefusal(fields, t.Request, resp.StatusCode); refusal != nil {
					return refusal
				}
				var request, reason string
				if resp.StatusCode == http.StatusBadRequest && len(fields) == 2 && engine.InputString(fields["request"], &request) && request == t.Request &&
					engine.InputString(fields["reason"], &reason) && reason == engine.ErrSkillSnapshotInvalid.Error() {
					return &engine.InputRefusal{Reason: reason}
				}
			}
		}
		return gatewayStatus(resp.StatusCode)
	}
	bodyLimit := &io.LimitedReader{R: resp.Body, N: gatewayBodyLimit}
	dec := json.NewDecoder(bodyLimit)
	if status == 0 {
		return dec.Decode(out)
	}
	var raw json.RawMessage
	if dec.Decode(&raw) != nil || dec.Decode(new(any)) != io.EOF || bodyLimit.N == 0 || !uniqueEditorFields(raw) {
		return errors.New("invalid editor gateway response")
	}
	return json.Unmarshal(raw, out)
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
