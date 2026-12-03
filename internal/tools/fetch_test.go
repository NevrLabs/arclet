package tools

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fetchServer points the resolver, trust store and final dial at one httptest
// TLS server, so the real vetting path runs and the connection lands locally.
func fetchServer(t *testing.T, handler http.Handler) {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	addr := srv.Listener.Addr().String()
	oldResolve, oldDial, oldRoots := webFetchResolve, webFetchDial, webFetchRoots
	webFetchRoots = pool
	webFetchResolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "private.test" {
			return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	webFetchDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	t.Cleanup(func() {
		srv.Close()
		webFetchResolve, webFetchDial, webFetchRoots = oldResolve, oldDial, oldRoots
	})
}

func runFetch(t *testing.T, target string) (webPage, error) {
	t.Helper()
	out, err := WebFetch().Run(t.Context(), json.RawMessage(`{"url":`+strconv.Quote(target)+`}`), "")
	if err != nil {
		return webPage{}, err
	}
	return out.(webPage), nil
}

func TestWebFetchHTML(t *testing.T) {
	fetchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != webFetchUserAgent {
			t.Errorf("user agent = %q", got)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<html><head><title>Fixture  page</title><style>p{color:red}</style></head>`+
			`<body><nav>menu</nav><script>tracker()</script><p>Hello <b>world</b></p><p>Second paragraph</p></body></html>`)
	}))
	page, err := runFetch(t, "https://example.com/page")
	if err != nil {
		t.Fatal(err)
	}
	if page.Trust != "untrusted_web" || page.Status != 200 || page.ContentType != "text/html" || page.Truncated {
		t.Errorf("page = %+v", page)
	}
	if page.URL != "https://example.com/page" {
		t.Errorf("final url = %q", page.URL)
	}
	if page.Title != "Fixture page" {
		t.Errorf("title = %q", page.Title)
	}
	if page.Text != "Hello world\nSecond paragraph" {
		t.Errorf("text = %q", page.Text)
	}
	for _, gone := range []string{"tracker", "menu", "color:red"} {
		if strings.Contains(page.Text, gone) {
			t.Errorf("text still contains %q", gone)
		}
	}
}

type refusal struct {
	name     string
	target   string
	want     error
	wantText string
}

func TestWebFetchRefusals(t *testing.T) {
	fetchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-private":
			http.Redirect(w, r, "https://private.test/secret", http.StatusFound)
			return
		case "/downgrade":
			http.Redirect(w, r, "http://example.com/plain", http.StatusFound)
			return
		case "/hop":
			http.Redirect(w, r, "/hop", http.StatusFound)
			return
		case "/binary":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write([]byte{0, 1, 2})
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "ok")
	}))
	cases := []refusal{
		{name: "plain http", target: "http://example.com/", want: errFetchScheme},
		{name: "file scheme", target: "file:///etc/passwd", want: errFetchScheme},
		{name: "userinfo", target: "https://user:pass@example.com/", want: errFetchScheme},
		{name: "loopback v4", target: "https://127.0.0.1/", want: errFetchHost},
		{name: "loopback v6", target: "https://[::1]/", want: errFetchHost},
		{name: "private v4", target: "https://10.0.0.5/", want: errFetchHost},
		{name: "cgnat", target: "https://100.64.0.1/", want: errFetchHost},
		{name: "metadata", target: "https://169.254.169.254/latest/meta-data/", want: errFetchHost},
		{name: "private name", target: "https://private.test/", want: errFetchHost},
		{name: "mapped private", target: "https://[::ffff:10.0.0.1]/", want: errFetchHost},
		{name: "compat private", target: "https://[::10.0.0.1]/", want: errFetchHost},
		{name: "nat64 private", target: "https://[64:ff9b::a00:1]/", want: errFetchHost},
		{name: "6to4", target: "https://[2002:a00:1::1]/", want: errFetchHost},
		{name: "this network", target: "https://0.1.2.3/", want: errFetchHost},
		{name: "reserved", target: "https://240.0.0.1/", want: errFetchHost},
		{name: "redirect private", target: "https://example.com/redirect-private", want: errFetchHost},
		{name: "redirect downgrade", target: "https://example.com/downgrade", want: errFetchScheme},
		{name: "redirect loop", target: "https://example.com/hop", want: errFetchRedirects},
		{name: "non-text", target: "https://example.com/binary", wantText: `"application/octet-stream"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := runFetch(t, c.target)
			if err == nil {
				t.Fatalf("%s fetched", c.target)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
			if c.wantText != "" && !strings.Contains(err.Error(), c.wantText) {
				t.Fatalf("error = %v, want %q", err, c.wantText)
			}
		})
	}
}

func TestWebFetchTruncatesOversizedBody(t *testing.T) {
	fetchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write(bytes.Repeat([]byte("a"), webFetchMaxBody+4096))
	}))
	page, err := runFetch(t, "https://example.com/big")
	if err != nil {
		t.Fatal(err)
	}
	if !page.Truncated || len(page.Text) != webFetchMaxText {
		t.Fatalf("truncated = %v, text = %d bytes", page.Truncated, len(page.Text))
	}
}

func TestWebFetchJSONPassThrough(t *testing.T) {
	fetchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"answer":42}`)
	}))
	page, err := runFetch(t, "https://example.com/data.json")
	if err != nil {
		t.Fatal(err)
	}
	if page.Text != `{"answer":42}` || page.ContentType != "application/json" || page.Title != "" {
		t.Errorf("page = %+v", page)
	}
}

func TestWebFetchTimeout(t *testing.T) {
	fetchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, "late")
	}))
	old := webFetchTimeout
	webFetchTimeout = 50 * time.Millisecond
	t.Cleanup(func() { webFetchTimeout = old })
	if _, err := runFetch(t, "https://example.com/slow"); !errors.Is(err, errFetchTimeout) {
		t.Fatalf("error = %v, want timeout", err)
	}
}

func TestWebFetchArgs(t *testing.T) {
	tool := WebFetch()
	for _, args := range []string{`{}`, `{"url":""}`, `{"url":"https://example.com/","extra":1}`, `{"url":3}`} {
		if tool.ValidateArgs(json.RawMessage(args)) {
			t.Errorf("accepted %s", args)
		}
		if _, err := tool.Run(t.Context(), json.RawMessage(args), ""); err == nil {
			t.Errorf("ran %s", args)
		}
	}
	if !tool.ValidateArgs(json.RawMessage(`{"url":"https://example.com/"}`)) {
		t.Error("refused a valid https URL")
	}
}
