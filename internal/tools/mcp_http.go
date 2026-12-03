package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"sync/atomic"
	"syscall"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

const mcpHTTPVersion = "2025-11-25"

var (
	errMCPSecret         = errors.New("mcp secret unavailable")
	errMCPSessionExpired = errors.New("mcp session expired")
)

// Session state is owned by the source's call slot.
type mcpHTTP struct {
	client            *http.Client
	resolve           func(context.Context, string, string) (string, error)
	endpoint, secret  string
	version, session  string
	listChanged       bool
	expired           bool
}

func newMCPHTTP(cfg mcpConfig, resolve func(context.Context, string, string) (string, error)) *mcpHTTP {
	endpoint, _ := secrets.ParseProviderEndpoint(cfg.url) // validated with the config
	dialer := &net.Dialer{}
	if endpoint.Scheme() == "http" {
		dialer.ControlContext = func(_ context.Context, _, address string, _ syscall.RawConn) error {
			host, _, _ := net.SplitHostPort(address)
			ip, err := netip.ParseAddr(host)
			if err != nil || !ip.Unmap().IsLoopback() {
				return engine.ErrMCPUnavailable
			}
			return nil
		}
	}
	return &mcpHTTP{endpoint: endpoint.URL(), secret: cfg.secret, resolve: resolve, client: &http.Client{
		Transport: &http.Transport{DialContext: dialer.DialContext, ForceAttemptHTTP2: true, MaxResponseHeaderBytes: mcpFrameLimit},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (h *mcpHTTP) reset() {
	h.session, h.version = "", ""
	h.listChanged, h.expired = false, false
}

func (h *mcpHTTP) exchange(ctx context.Context, message mcpRequest, changed func()) (json.RawMessage, error) {
	var token string
	if h.secret != "" {
		if h.resolve == nil {
			return nil, errMCPSecret
		}
		var err error
		token, err = h.resolve(ctx, h.secret, h.endpoint)
		if err != nil || token == "" {
			return nil, errMCPSecret
		}
	}
	message.JSONRPC = "2.0"
	var frame bytes.Buffer
	enc := json.NewEncoder(&frame)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(message); err != nil || frame.Len() > mcpFrameLimit+1 {
		return nil, errMCPProtocol
	}
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.endpoint, &frame)
	if err != nil {
		return nil, errMCPProtocol
	}
	req.GetBody = nil // never let net/http reproduce the POST body
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if h.version != "" {
		req.Header.Set("MCP-Protocol-Version", h.version)
	}
	if h.session != "" {
		req.Header.Set("Mcp-Session-Id", h.session)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		// Before GotConn no request bytes could have gone out. Once handed a
		// connection even a failed write may be partial; timeouts are uncertain.
		var netErr net.Error
		if connected.Load() || errors.As(err, &netErr) && netErr.Timeout() {
			return nil, engine.ErrMCPPeerLost
		}
		return nil, engine.ErrMCPUnavailable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound && h.session != "":
		h.expired = true
		return nil, errMCPSessionExpired
	case resp.StatusCode >= 500:
		return nil, engine.ErrMCPPeerLost
	case message.ID == 0 && resp.StatusCode == http.StatusAccepted:
		return nil, nil
	case resp.StatusCode != http.StatusOK || message.ID == 0:
		return nil, errMCPProtocol
	}
	kind, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, errMCPProtocol
	}
	var reply mcpReply
	switch kind {
	case "application/json":
		body, err := io.ReadAll(io.LimitReader(resp.Body, mcpFrameLimit+1))
		if err != nil {
			return nil, engine.ErrMCPPeerLost
		}
		if len(body) > mcpFrameLimit {
			return nil, errMCPFrame
		}
		method, id, parsed, ok := mcpMessage(body)
		if !ok || method != "" || id != message.ID {
			return nil, errMCPProtocol
		}
		reply = parsed
	case "text/event-stream":
		reply, err = mcpSSEReply(resp.Body, message.ID, h.listChanged, changed)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errMCPProtocol
	}
	if message.Method == "initialize" && reply.err == nil {
		ids := resp.Header.Values("Mcp-Session-Id")
		if len(ids) > 1 || len(ids) == 1 && !validMCPSessionID(ids[0]) {
			return nil, errMCPProtocol
		}
		if len(ids) == 1 {
			h.session = ids[0]
		}
	}
	return reply.result, reply.err
}

func validMCPSessionID(id string) bool {
	if id == "" {
		return false
	}
	for i := range len(id) {
		if id[i] < '!' || id[i] > '~' {
			return false
		}
	}
	return true
}

func mcpSSEReply(r io.Reader, want int64, listChanged bool, changed func()) (mcpReply, error) {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 4096), mcpFrameLimit+8)
	var event bytes.Buffer
	for lines.Scan() {
		line := lines.Bytes()
		if len(line) == 0 {
			if event.Len() == 0 {
				continue
			}
			method, id, reply, ok := mcpMessage(event.Bytes())
			if !ok {
				return mcpReply{}, errMCPProtocol
			}
			if method == "" && id == want {
				return reply, nil
			}
			if method == mcpListChanged && listChanged {
				changed()
			}
			event.Reset()
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		if !bytes.Equal(field, []byte("data")) {
			continue
		}
		value, _ = bytes.CutPrefix(value, []byte(" "))
		if event.Len()+len(value) > mcpFrameLimit {
			return mcpReply{}, errMCPFrame
		}
		event.Write(value)
		event.WriteByte('\n')
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		return mcpReply{}, errMCPFrame
	}
	return mcpReply{}, engine.ErrMCPPeerLost // stream ended without a matching reply
}
