package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type webReadyOutput chan string

func (c webReadyOutput) Write(p []byte) (int, error) {
	c <- strings.TrimSpace(string(p))
	return len(p), nil
}

func TestWebListenerOptIn(t *testing.T) {
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	for _, flag := range []string{"unset", "0", "invalid"} {
		t.Run(flag, func(t *testing.T) {
			t.Setenv("ARCLET_WEB_UI", flag)
			if flag == "unset" {
				stepMust(t, os.Unsetenv("ARCLET_WEB_UI"))
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var out bytes.Buffer
			if err := run(ctx, []string{"web", "serve"}, nil, &out); err == nil || !strings.Contains(err.Error(), "ARCLET_WEB_UI") || out.Len() != 0 {
				t.Fatal("web serve did not refuse startup without explicit opt-in")
			}
			for _, name := range []string{"web.sock", "web.lock"} {
				if _, err := os.Lstat(filepath.Join(home, name)); !os.IsNotExist(err) {
					t.Fatalf("disabled web startup touched %s", name)
				}
			}
		})
	}
}

func TestWebCLIReadOnlyListener(t *testing.T) {
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	t.Setenv("ARCLET_WEB_UI", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	command := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(ctx, append([]string{"web"}, args...), strings.NewReader(""), &out)
		return strings.TrimSpace(out.String()), err
	}
	ready := make(webReadyOutput, 2)
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = run(ctx, []string{"web", "serve"}, strings.NewReader(""), ready)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("web serve did not stop")
		}
	}()
	var address string
	select {
	case address = <-ready:
	case <-done:
		t.Fatalf("web serve did not start: %v", serveErr)
	case <-ctx.Done():
		t.Fatal("no advertised login URL")
	}
	u, err := url.Parse(address)
	stepMust(t, err)
	if u.Scheme != "http" || !strings.HasSuffix(u.Hostname(), ".localhost") || u.Port() == "" || u.Path != "/login" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("invalid advertised login URL")
	}
	info, err := os.Lstat(filepath.Join(home, "web.sock"))
	stepMust(t, err)
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 {
		t.Fatal("control socket is not owner-only")
	}
	if out, err := command("serve"); err == nil || out != "" {
		t.Fatal("second listener was not refused")
	}
	jar, err := cookiejar.New(nil)
	stepMust(t, err)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		if addr != u.Host {
			return nil, io.ErrUnexpectedEOF
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", u.Port()))
	}}
	defer transport.CloseIdleConnections()
	browser := &http.Client{Transport: transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	origin := "http://" + u.Host
	check := func(method, path, code string, status int) (*http.Response, string) {
		t.Helper()
		var form io.Reader
		if method == http.MethodPost {
			form = strings.NewReader(url.Values{"code": {code}}.Encode())
		}
		r, err := http.NewRequestWithContext(ctx, method, origin+path, form)
		stepMust(t, err)
		if form != nil {
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		res, err := browser.Do(r)
		stepMust(t, err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		stepMust(t, err)
		if res.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, res.StatusCode, status)
		}
		if !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'none'") || res.Header.Get("Cache-Control") != "no-store" ||
			res.Header.Get("Cross-Origin-Opener-Policy") != "same-origin" || res.Header.Get("Permissions-Policy") != "camera=(), microphone=(), geolocation=()" {
			t.Fatal("missing response policy")
		}
		if code != "" && (strings.Contains(res.Header.Get("Location"), code) || strings.Contains(string(body), code)) {
			t.Fatal("login code escaped the form submission")
		}
		return res, string(body)
	}
	check(http.MethodGet, "/settings", "", http.StatusUnauthorized)
	check(http.MethodGet, "/login", "", http.StatusOK)
	code, err := command("login")
	stepMust(t, err)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(code) {
		t.Fatal("login did not emit exactly one code")
	}
	login, _ := check(http.MethodPost, "/login", code, http.StatusSeeOther)
	if login.Header.Get("Location") != "/" {
		t.Fatal("invalid login redirect")
	}
	check(http.MethodPost, "/login", code, http.StatusForbidden)
	settings, page := check(http.MethodGet, "/settings", "", http.StatusOK) // No gateway; health view still renders.
	_, rest, ok := strings.Cut(page, "<style>")
	style, _, closed := strings.Cut(rest, "</style>")
	digest := sha256.Sum256([]byte(style))
	if !ok || !closed || !strings.Contains(settings.Header.Get("Content-Security-Policy"), "style-src 'sha256-"+base64.StdEncoding.EncodeToString(digest[:])+"'") || strings.Contains(page, " style=") {
		t.Fatal("response policy does not match the rendered stylesheet")
	}
	check(http.MethodGet, "/logout", "", http.StatusNotFound)
	pending, err := command("login")
	stepMust(t, err)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(pending) || pending == code {
		t.Fatal("login did not rotate the pending code")
	}
	_, err = command("logout", "--all")
	stepMust(t, err)
	check(http.MethodGet, "/settings", "", http.StatusUnauthorized)
	check(http.MethodPost, "/login", pending, http.StatusForbidden)
	cancel()
	select {
	case <-done:
		stepMust(t, serveErr)
	case <-time.After(3 * time.Second):
		t.Fatal("web serve did not stop")
	}
	if _, err := os.Lstat(filepath.Join(home, "web.sock")); !os.IsNotExist(err) {
		t.Fatal("control socket remained after shutdown")
	}
	conn, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", u.Port()), time.Second)
	if err == nil {
		conn.Close()
		t.Fatal("browser listener remained after shutdown")
	}
}
