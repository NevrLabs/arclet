package tools

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
)

const (
	mcpVersion        = "2025-06-18"
	mcpFrameLimit     = 64 << 10
	mcpGrace          = 250 * time.Millisecond
	MaxMCPConfigBytes = 16 << 10
)

var (
	mcpServerName    = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	mcpToolName      = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	mcpEnvName       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	errMCPConfig     = errors.New("invalid MCP tool source config")
	errMCPInit       = errors.New("mcp initialize refused")
	errMCPCatalog    = errors.New("mcp catalog refused")
	errMCPCleanup    = errors.New("mcp process cleanup unconfirmed")
	errMCPIO         = errors.New("mcp pipe lost")
	errMCPFrame      = errors.New("mcp_frame_too_large")
	errMCPProtocol   = errors.New("mcp_protocol_error")
	errMCPTimeout    = errors.New("mcp_timeout")
	errMCPResultSize = errors.New("mcp_result_too_large")
	errMCPArgs       = errors.New("mcp_invalid_arguments")
	errMCPTool       = errors.New("mcp_tool_error")
	errMCPResult     = errors.New("mcp_unsupported_result")
)

type mcpObject = map[string]any

// Decode exact keys throughout the catalog, without rounding JSON numbers or
// normalizing malformed strings. Marshaling the resulting maps sorts keys.
func mcpJSON(raw []byte) (any, bool) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func() (any, bool)
	value = func() (any, bool) {
		start := d.InputOffset()
		tok, err := d.Token()
		if err != nil {
			return nil, false
		}
		switch tok {
		case json.Delim('{'):
			obj := make(mcpObject)
			for d.More() {
				key, ok := value()
				name, stringKey := key.(string)
				if !ok || !stringKey {
					return nil, false
				}
				if _, duplicate := obj[name]; duplicate {
					return nil, false
				}
				v, ok := value()
				if !ok {
					return nil, false
				}
				obj[name] = v
			}
			_, _ = d.Token() // json.Valid already checked the closing delimiter.
			return obj, true
		case json.Delim('['):
			arr := make([]any, 0)
			for d.More() {
				v, ok := value()
				if !ok {
					return nil, false
				}
				arr = append(arr, v)
			}
			_, _ = d.Token()
			return arr, true
		default:
			if s, ok := tok.(string); ok && (strings.ContainsRune(s, 0) || strings.ContainsRune(s, utf8.RuneError)) {
				return s, engine.InputString(bytes.TrimLeft(raw[start:d.InputOffset()], " \t\r\n,:"), &s)
			}
			return tok, true
		}
	}
	return value()
}

func mcpFields(obj mcpObject, names ...string) bool {
	if obj == nil {
		return false
	}
	for key := range obj {
		if !slices.Contains(names, key) {
			return false
		}
	}
	return true
}

func mcpStrings(obj mcpObject, key string) ([]string, bool) {
	raw, exists := obj[key]
	if !exists {
		return []string{}, true
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, value := range arr {
		s, ok := value.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

type mcpConfig struct {
	server, command, cwd, revision string
	args, envNames, env            []string
	policy                         mcpObject
}

func (c mcpConfig) alias(name string) string { return "mcp__" + c.server + "__" + name }

func (c mcpConfig) validName(name string) bool {
	return len(c.alias(name)) <= 64 && mcpToolName.MatchString(name)
}

func mcpPath(v any, directory bool) (string, bool) {
	s, ok := v.(string)
	if !ok || !filepath.IsAbs(s) {
		return "", false
	}
	s, err := filepath.EvalSymlinks(s)
	if err != nil {
		return "", false
	}
	st, err := os.Stat(s)
	return s, err == nil && (directory && st.IsDir() || !directory && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0)
}

func ValidMCPSourceName(name string) bool { return mcpServerName.MatchString(name) }

func ValidateMCPConfig(name string, raw []byte) error {
	if len(raw) > MaxMCPConfigBytes {
		return errMCPConfig
	}
	_, err := parseMCPConfig(name, raw)
	return err
}

func parseMCPConfig(name string, raw []byte) (mcpConfig, error) {
	c := mcpConfig{server: name}
	// JSONB adds whitespace on readback; bound the compact config as well as stdin.
	var compact bytes.Buffer
	if !ValidMCPSourceName(name) || len(raw) > 2*MaxMCPConfigBytes || json.Compact(&compact, raw) != nil || compact.Len() > MaxMCPConfigBytes {
		return c, errMCPConfig
	}
	v, ok := mcpJSON(compact.Bytes())
	obj, _ := v.(mcpObject)
	if !ok || !mcpFields(obj, "command", "args", "cwd", "env_allow", "revision", "tools") {
		return c, errMCPConfig
	}
	c.revision, _ = obj["revision"].(string)
	c.policy, _ = obj["tools"].(mcpObject)
	c.command, ok = mcpPath(obj["command"], false)
	if !ok || strings.TrimSpace(c.revision) == "" {
		return c, errMCPConfig
	}
	if c.cwd, ok = mcpPath(obj["cwd"], true); !ok {
		return c, errMCPConfig
	}
	if c.args, ok = mcpStrings(obj, "args"); !ok {
		return c, errMCPConfig
	}
	if c.envNames, ok = mcpStrings(obj, "env_allow"); !ok {
		return c, errMCPConfig
	}
	slices.Sort(c.envNames)
	c.env = make([]string, 0, len(c.envNames)) // non-nil even when nothing is forwarded
	for i, name := range c.envNames {
		if !mcpEnvName.MatchString(name) || strings.HasPrefix(name, "ARCLET_") || strings.HasPrefix(name, "PG") || i > 0 && name == c.envNames[i-1] {
			return c, errMCPConfig
		}
		if val, set := os.LookupEnv(name); set {
			c.env = append(c.env, name+"="+val)
		}
	}
	for name, policy := range c.policy {
		if !c.validName(name) || policy != "safe" && policy != "unsafe" {
			return c, errMCPConfig
		}
	}
	if len(c.policy) == 0 {
		return c, errMCPConfig
	}
	return c, nil
}

func mcpDescription(obj mcpObject) (string, bool) {
	v, exists := obj["description"]
	s, ok := v.(string)
	return s, !exists || ok
}

// Only closed objects of string/boolean properties are supported.
func mcpValidator(schema mcpObject) func(json.RawMessage) bool {
	if !mcpFields(schema, "type", "properties", "additionalProperties", "required", "description") || schema["type"] != "object" || schema["additionalProperties"] != false {
		return nil
	}
	if _, ok := mcpDescription(schema); !ok {
		return nil
	}
	props, ok := schema["properties"].(mcpObject)
	if !ok {
		return nil
	}
	types := make(map[string]string, len(props))
	for name, v := range props {
		p, _ := v.(mcpObject)
		if !mcpFields(p, "type", "description") || p["type"] != "string" && p["type"] != "boolean" {
			return nil
		}
		if _, ok := mcpDescription(p); !ok {
			return nil
		}
		types[name] = p["type"].(string)
	}
	required, ok := mcpStrings(schema, "required")
	if !ok {
		return nil
	}
	slices.Sort(required)
	for i, name := range required {
		if types[name] == "" || i > 0 && name == required[i-1] {
			return nil
		}
	}
	return func(raw json.RawMessage) bool {
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil || compact.Len() > 8<<10 {
			return false
		}
		v, ok := mcpJSON(compact.Bytes())
		args, obj := v.(mcpObject)
		if !ok || !obj {
			return false
		}
		for name, val := range args {
			switch val.(type) {
			case string:
				if types[name] == "string" {
					continue
				}
			case bool:
				if types[name] == "boolean" {
					continue
				}
			}
			return false
		}
		for _, name := range required {
			if _, exists := args[name]; !exists {
				return false
			}
		}
		return true
	}
}

// MCPStdio owns one configured server and one cancellable call slot.
// ponytail: one automatic replacement per instance, with the same catalog.
type MCPStdio struct {
	gateway    context.Context
	stop       context.Context
	cancelStop context.CancelCauseFunc
	admission  sync.Mutex
	slot       chan struct{}
	peer       *mcpPeer // writes hold admission and the slot (or precede publication)

	// Owned by the slot after startup.
	config             mcpConfig
	digest             [32]byte
	nextID             int64
	replaced, mismatch bool
}

func StartMCPStdio(ctx, gateway context.Context, name string, raw []byte) (*MCPStdio, map[string]engine.Tool, error) {
	cfg, err := parseMCPConfig(name, raw)
	if err != nil {
		return nil, nil, err
	}
	stop, cancel := context.WithCancelCause(context.Background())
	s := &MCPStdio{gateway: gateway, stop: stop, cancelStop: cancel, config: cfg, slot: make(chan struct{}, 1)}
	digest, catalog, err := s.discover(ctx)
	var tools map[string]engine.Tool
	if err == nil {
		s.digest = digest
		tools, err = s.tools(catalog)
	}
	if err == nil && (s.stopped() || s.peer.failure() != nil) {
		err = engine.ErrMCPUnavailable
	}
	if err != nil {
		if cleanup := s.close(false); cleanup != nil {
			// Hand back custody so a later refresh cannot start a second peer.
			return s, nil, errors.Join(err, cleanup)
		}
		return nil, nil, err
	}
	return s, tools, nil
}

func (s *MCPStdio) stopped() bool { return s.stop.Err() != nil || s.gateway.Err() != nil }

func (s *MCPStdio) StopAdmission() {
	s.admission.Lock()
	s.cancelStop(engine.ErrMCPDrain)
	s.admission.Unlock()
}

// Withdraw stops a source, not the gateway. Retire the peer before waiting
// for the call slot so a sent read observes the usual peer-lost path.
func (s *MCPStdio) Withdraw() {
	s.admission.Lock()
	defer s.admission.Unlock()
	s.cancelStop(engine.ErrMCPWithdrawn)
	if s.peer != nil {
		s.peer.retire(errMCPIO, true)
	}
}

func (s *MCPStdio) Close() error { return s.close(true) }

func (s *MCPStdio) close(graceful bool) error {
	s.StopAdmission()
	s.slot <- struct{}{}
	defer func() { <-s.slot }()
	if s.peer != nil {
		s.peer.retire(errMCPIO, graceful)
		<-s.peer.cleaned
		return s.peer.cleanupErr
	}
	return nil
}

func (s *MCPStdio) discover(ctx context.Context) ([32]byte, []mcpObject, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	zero := [32]byte{}
	s.admission.Lock()
	if s.stopped() || ctx.Err() != nil {
		s.admission.Unlock()
		return zero, nil, engine.ErrMCPUnavailable
	}
	p, err := startMCPPeer(s.config)
	if err == nil {
		s.peer = p
	}
	s.admission.Unlock()
	if err != nil {
		return zero, nil, err
	}
	init, err := s.request(ctx, "initialize", mcpObject{
		"protocolVersion": mcpVersion, "capabilities": mcpObject{},
		"clientInfo": mcpObject{"name": "Arclet", "version": "1"},
	})
	if err != nil || !mcpInitialized(init) {
		return zero, nil, errMCPInit
	}
	if err := p.write(ctx, mcpRequest{Method: "notifications/initialized"}); err != nil {
		return zero, nil, errMCPInit
	}
	raw, err := s.request(ctx, "tools/list", nil)
	if err != nil {
		return zero, nil, errMCPCatalog
	}
	digest, catalog, err := s.config.catalog(raw)
	if ctx.Err() != nil {
		return zero, nil, errMCPCatalog
	}
	return digest, catalog, err
}

func mcpInitialized(raw json.RawMessage) bool {
	v, ok := mcpJSON(raw)
	obj, _ := v.(mcpObject)
	info, _ := obj["serverInfo"].(mcpObject)
	name, _ := info["name"].(string)
	version, _ := info["version"].(string)
	caps, _ := obj["capabilities"].(mcpObject)
	tools, okTools := caps["tools"].(mcpObject)
	if changed, set := tools["listChanged"]; set {
		if _, ok := changed.(bool); !ok {
			return false
		}
	}
	return ok && obj["protocolVersion"] == mcpVersion && strings.TrimSpace(name) != "" && strings.TrimSpace(version) != "" && okTools
}

func (c mcpConfig) catalog(raw json.RawMessage) ([32]byte, []mcpObject, error) {
	zero := [32]byte{}
	v, ok := mcpJSON(raw)
	obj, _ := v.(mcpObject)
	arr, array := obj["tools"].([]any)
	cursor, hasCursor := obj["nextCursor"]
	if !ok || !array || len(arr) > 32 || hasCursor && cursor != "" {
		return zero, nil, errMCPCatalog
	}
	byName := make(map[string]mcpObject, len(arr))
	var names []string
	for _, item := range arr {
		decl, _ := item.(mcpObject)
		name, _ := decl["name"].(string)
		if !c.validName(name) || byName[name] != nil {
			return zero, nil, errMCPCatalog
		}
		byName[name] = decl
		names = append(names, name)
	}
	slices.Sort(names)
	catalog := make([]mcpObject, 0, len(names))
	for _, name := range names {
		catalog = append(catalog, byName[name])
	}
	canonical, err := json.Marshal([]any{"arclet-mcp-catalog/v1", mcpVersion, c.server, c.command, c.cwd, c.args, c.envNames, c.revision, c.policy, catalog})
	if err != nil {
		return zero, nil, errMCPCatalog
	}
	return sha256.Sum256(canonical), catalog, nil
}

func (s *MCPStdio) tools(catalog []mcpObject) (map[string]engine.Tool, error) {
	out := make(map[string]engine.Tool)
	for _, decl := range catalog {
		name := decl["name"].(string)
		replay, ok := s.config.policy[name].(string)
		if !ok {
			continue
		}
		if raw, set := decl["annotations"]; set {
			anno, ok := raw.(mcpObject)
			if !ok {
				return nil, errMCPCatalog
			}
			if hint, set := anno["readOnlyHint"]; set {
				readOnly, ok := hint.(bool)
				if !ok || replay == "safe" && !readOnly {
					return nil, errMCPCatalog
				}
			}
		}
		schema, _ := decl["inputSchema"].(mcpObject)
		validate := mcpValidator(schema)
		desc, ok := mcpDescription(decl)
		if validate == nil || !ok {
			return nil, errMCPCatalog
		}
		wire, err := json.Marshal(schema)
		if err != nil {
			return nil, errMCPCatalog
		}
		out[s.config.alias(name)] = engine.Tool{
			Version: 1, Replay: replay, Scope: fmt.Sprintf("arclet-mcp-tool/v1:%x:%s", s.digest, name),
			Description: desc, Schema: wire, MCPValidate: validate,
			Run: func(ctx context.Context, args json.RawMessage, _ string) (any, error) {
				return s.call(ctx, name, args, validate)
			},
		}
	}
	for name := range s.config.policy {
		if out[s.config.alias(name)].MCPValidate == nil {
			return nil, errMCPCatalog
		}
	}
	return out, nil
}

func (s *MCPStdio) call(attempt context.Context, name string, args json.RawMessage, validate func(json.RawMessage) bool) (any, error) {
	ctx, cancel := context.WithTimeout(attempt, 4*time.Second)
	defer cancel()
	drain := engine.MCPDrainContext(attempt)
	unsent, cancelUnsent := context.WithCancel(ctx)
	wakeStop := context.AfterFunc(s.stop, cancelUnsent)
	wakeDrain := context.AfterFunc(drain, cancelUnsent)
	defer func() { wakeStop(); wakeDrain(); cancelUnsent() }()
	admission := func() error {
		if attempt.Err() != nil {
			return context.Cause(attempt)
		}
		if cause := context.Cause(s.stop); cause != nil {
			return cause
		}
		if s.gateway.Err() != nil || drain.Err() != nil {
			return engine.ErrMCPDrain
		}
		if ctx.Err() != nil {
			return errMCPTimeout
		}
		return nil
	}
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	case <-unsent.Done():
		return nil, admission()
	}
	if err := admission(); err != nil {
		return nil, err
	}
	if !validate(args) {
		return nil, errMCPArgs
	}
	if err := s.ready(unsent); err != nil {
		if refused := admission(); refused != nil && refused != errMCPTimeout {
			return nil, refused
		}
		return nil, err // readiness was not proved, even if the budget expired
	}

	// Authorize the write under the stop lock. From here onward use only the
	// attempt/budget context: a gateway stop must not cancel a sent read.
	s.admission.Lock()
	if err := admission(); err != nil {
		s.admission.Unlock()
		return nil, err
	}
	p := s.peer
	id, reply, err := s.begin()
	s.admission.Unlock()
	if err != nil {
		return nil, engine.ErrMCPUnavailable
	}
	raw, err := p.exchange(ctx, mcpRequest{ID: id, Method: "tools/call", Params: mcpObject{"name": name, "arguments": args}}, reply)
	if ctx.Err() != nil {
		p.retire(errMCPIO, false)
		<-p.cleaned
		if attempt.Err() != nil {
			return nil, context.Cause(attempt)
		}
		return nil, errMCPTimeout
	}
	if err != nil && err != errMCPTool {
		p.retire(err, false)
		<-p.cleaned
		if err == errMCPIO {
			return nil, engine.ErrMCPPeerLost
		}
	}
	if err != nil {
		if err == engine.ErrMCPUnavailable && context.Cause(s.stop) == engine.ErrMCPWithdrawn {
			return nil, engine.ErrMCPWithdrawn // withdrawal won before the pipe write
		}
		return nil, err
	}
	return mcpProject(raw)
}

func (s *MCPStdio) ready(ctx context.Context) error {
	if s.mismatch {
		return engine.ErrMCPCatalogMismatch
	}
	old := s.peer
	if old.failure() == nil {
		return nil
	}
	if s.replaced {
		return engine.ErrMCPUnavailable
	}
	select {
	case <-ctx.Done():
		return engine.ErrMCPUnavailable
	case <-old.cleaned:
		if old.cleanupErr != nil {
			return engine.ErrMCPUnavailable
		}
	}
	select {
	case <-ctx.Done():
		return engine.ErrMCPUnavailable
	case <-time.After(mcpGrace):
	}
	s.replaced = true
	digest, _, err := s.discover(ctx)
	if err != nil {
		s.peer.retire(errMCPIO, false)
		return engine.ErrMCPUnavailable
	}
	if s.peer.failure() != nil {
		return engine.ErrMCPUnavailable
	}
	if digest != s.digest {
		s.mismatch = true // keyed by the single configured server, not by tool alias
		s.peer.retire(errMCPIO, false)
		return engine.ErrMCPCatalogMismatch
	}
	return nil
}

func mcpProject(raw json.RawMessage) (any, error) {
	if len(raw) > 16<<10 {
		return nil, errMCPResultSize
	}
	fields, ok := engine.InputFields(raw)
	if !ok {
		return nil, errMCPResult
	}
	switch string(fields["isError"]) {
	case "true":
		return nil, errMCPTool
	case "false", "":
	default:
		return nil, errMCPResult
	}
	var content []json.RawMessage
	if fields["structuredContent"] != nil || json.Unmarshal(fields["content"], &content) != nil || content == nil {
		return nil, errMCPResult
	}
	text := make([]string, 0, len(content))
	for _, raw := range content {
		block, ok := engine.InputFields(raw)
		var kind, value string
		if !ok || len(block) != 2 || !engine.InputString(block["type"], &kind) || kind != "text" || !engine.InputString(block["text"], &value) {
			return nil, errMCPResult
		}
		text = append(text, value)
	}
	return text, nil
}

// The reader owns stdout and only publishes one reply for a registered ID.
// fail/cleaned have separate lifetimes: no replacement before confirmed reap.
type mcpPeer struct {
	cmd             *exec.Cmd
	in, out, stderr *os.File
	mu              sync.Mutex
	pendingID       int64
	pending         chan mcpReply
	failed          chan struct{}
	fail            error
	cleaned         chan struct{}
	cleanupErr      error
}

type mcpReply struct {
	result json.RawMessage
	err    error
}

type mcpRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

func startMCPPeer(c mcpConfig) (*mcpPeer, error) {
	var child, parent [3]*os.File
	for i := range child {
		r, w, err := os.Pipe()
		if err != nil {
			for j := range i {
				child[j].Close()
				parent[j].Close()
			}
			return nil, engine.ErrMCPUnavailable
		}
		child[i], parent[i] = w, r
		if i == 0 {
			child[i], parent[i] = r, w
		}
	}
	cmd := exec.Command(c.command, c.args...)
	cmd.Dir, cmd.Env = c.cwd, c.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = child[0], child[1], child[2]
	err := cmd.Start() // use actual FDs so Wait never joins a pipe copy
	for _, f := range child {
		f.Close()
	}
	if err != nil {
		for _, f := range parent {
			f.Close()
		}
		return nil, engine.ErrMCPUnavailable
	}
	p := &mcpPeer{cmd: cmd, in: parent[0], out: parent[1], stderr: parent[2], failed: make(chan struct{}), cleaned: make(chan struct{})}
	go p.read()
	go func() {
		var discard [4096]byte
		for {
			if _, err := p.stderr.Read(discard[:]); err != nil {
				return
			}
		}
	}()
	return p, nil
}

func (p *mcpPeer) failure() error {
	select {
	case <-p.failed:
		return p.fail
	default:
		return nil
	}
}

func (p *mcpPeer) retire(reason error, graceful bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return
	}
	p.fail = reason
	p.pending = nil
	close(p.failed)
	go p.cleanup(graceful)
}

func (p *mcpPeer) cleanup(graceful bool) {
	defer close(p.cleaned)
	p.in.Close()
	// Keep the unreaped leader PID reserved until the last group signal,
	// even if it exited on EOF and only its descendants are still alive.
	pid := p.cmd.Process.Pid
	if graceful {
		// Don't treat leader exit as proof that the group is empty.
		time.Sleep(mcpGrace)
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		time.Sleep(mcpGrace)
	}
	p.out.Close()
	p.stderr.Close()
	killErr := syscall.Kill(-pid, syscall.SIGKILL)
	wait := make(chan bool, 1)
	go func() {
		_ = p.cmd.Wait()
		wait <- p.cmd.ProcessState != nil
	}()
	select {
	case reaped := <-wait:
		// Darwin reports EPERM for zombie-only groups; after reap, only probe for absence, never send a signal to a potentially reused PGID.
		if reaped && killErr == syscall.EPERM && syscall.Kill(-pid, 0) == syscall.ESRCH {
			killErr = nil
		}
		if !reaped || killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			p.cleanupErr = errMCPCleanup
		}
	case <-time.After(time.Second):
		p.cleanupErr = errMCPCleanup
	}
}

func (p *mcpPeer) read() {
	r := bufio.NewReaderSize(p.out, mcpFrameLimit+1)
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			if err == bufio.ErrBufferFull {
				p.retire(errMCPFrame, false)
			} else {
				p.retire(errMCPIO, false)
			}
			return
		}
		if !p.receive(line[:len(line)-1]) {
			p.retire(errMCPProtocol, false)
			return
		}
	}
}

func (p *mcpPeer) receive(raw []byte) bool {
	f, ok := engine.InputFields(raw)
	var version string
	if !ok || !engine.InputString(f["jsonrpc"], &version) || version != "2.0" {
		return false
	}
	if method, exists := f["method"]; exists {
		var name string
		if f["id"] != nil || f["result"] != nil || f["error"] != nil || !engine.InputString(method, &name) || name == "" {
			return false // unsolicited request or malformed notification
		}
		if params := f["params"]; params != nil && params[0] != '{' && params[0] != '[' {
			return false
		}
		return len(f) == 2 || len(f) == 3 && f["params"] != nil // no queue and no relist
	}
	id, err := strconv.ParseInt(string(f["id"]), 10, 64)
	if err != nil || len(f) != 3 || (f["result"] == nil) == (f["error"] == nil) {
		return false
	}
	reply := mcpReply{result: f["result"]}
	if raw := f["error"]; raw != nil {
		errFields, ok := engine.InputFields(raw)
		var message string
		_, err := strconv.ParseInt(string(errFields["code"]), 10, 64)
		if !ok || err != nil || !engine.InputString(errFields["message"], &message) {
			return false
		}
		reply.err = errMCPTool
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending == nil || id != p.pendingID {
		return false
	}
	p.pending <- reply
	p.pending = nil
	return true
}

func (s *MCPStdio) begin() (int64, <-chan mcpReply, error) {
	p := s.peer
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return 0, nil, p.fail
	}
	s.nextID++
	p.pendingID = s.nextID
	p.pending = make(chan mcpReply, 1)
	return p.pendingID, p.pending, nil
}

func (p *mcpPeer) write(ctx context.Context, req mcpRequest) error {
	req.JSONRPC = "2.0"
	var frame bytes.Buffer
	enc := json.NewEncoder(&frame)
	enc.SetEscapeHTML(false) // don't expand validated argument JSON before send
	if err := enc.Encode(req); err != nil || frame.Len() > mcpFrameLimit+1 {
		return errMCPProtocol
	}
	deadline, _ := ctx.Deadline()
	if ctx.Err() != nil {
		return errMCPTimeout
	}
	if p.in.SetWriteDeadline(deadline) != nil {
		return engine.ErrMCPUnavailable // no write started
	}
	// The deadline handles the budget, AfterFunc also wakes on earlier Cancel.
	woken := make(chan struct{})
	wake := context.AfterFunc(ctx, func() {
		_ = p.in.SetWriteDeadline(time.Now())
		close(woken)
	})
	defer func() {
		if !wake() {
			<-woken
		}
	}()
	if fail := p.failure(); fail != nil {
		if fail == errMCPIO {
			return engine.ErrMCPUnavailable // no write started
		}
		return fail
	}
	if _, err := p.in.Write(frame.Bytes()); err != nil {
		if fail := p.failure(); fail != nil {
			return fail
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return errMCPTimeout
		}
		return errMCPIO
	}
	return nil
}

func (p *mcpPeer) exchange(ctx context.Context, req mcpRequest, reply <-chan mcpReply) (json.RawMessage, error) {
	if err := p.write(ctx, req); err != nil {
		return nil, err
	}
	select {
	case r := <-reply:
		return r.result, r.err
	case <-ctx.Done():
		return nil, errMCPTimeout
	case <-p.failed:
		select {
		case r := <-reply: // a complete matched reply precedes the pipe loss
			return r.result, r.err
		default:
			return nil, p.fail
		}
	}
}

func (s *MCPStdio) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id, reply, err := s.begin()
	if err != nil {
		return nil, err
	}
	return s.peer.exchange(ctx, mcpRequest{ID: id, Method: method, Params: params}, reply)
}
