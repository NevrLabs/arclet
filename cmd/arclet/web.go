package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const webUsage = "arclet web serve | web login | web logout --all"

func runWeb(ctx context.Context, args []string, out io.Writer) error {
	var route string
	var status int
	switch {
	case len(args) == 1 && args[0] == "serve":
		return serveWeb(ctx, out)
	case len(args) == 1 && args[0] == "login":
		route, status = "/login", http.StatusOK
	case len(args) == 2 && args[0] == "logout" && args[1] == "--all":
		route, status = "/logout", http.StatusNoContent
	default:
		return errors.New("usage: " + webUsage)
	}
	gateway, err := socketPath(false)
	if err != nil {
		return err
	}
	path := filepath.Join(filepath.Dir(gateway), "web.sock")
	unconfirmed := errors.New("web control request unconfirmed")
	info, err := os.Lstat(path)
	if err != nil || !privateWebSocket(info) {
		return unconfirmed
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://arclet-web"+route, nil)
	if err != nil {
		return unconfirmed
	}
	res, err := client.Do(req)
	if err != nil {
		return unconfirmed
	}
	defer res.Body.Close()
	if res.StatusCode != status {
		return unconfirmed
	}
	if route == "/logout" {
		return nil
	}
	code, err := io.ReadAll(io.LimitReader(res.Body, 33))
	if err != nil || len(code) != 32 {
		return unconfirmed
	}
	if _, err := hex.DecodeString(string(code)); err != nil {
		return unconfirmed
	}
	if _, err := fmt.Fprintln(out, string(code)); err != nil {
		return errors.New("cannot print web login code")
	}
	return nil
}

func privateWebSocket(info os.FileInfo) bool {
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(owner.Uid) == os.Geteuid() && info.Mode()&os.ModeSocket != 0 && info.Mode().Perm() == 0600
}

func serveWeb(ctx context.Context, out io.Writer) error {
	if os.Getenv("ARCLET_WEB_UI") != "1" {
		return errors.New("web listener disabled; set ARCLET_WEB_UI=1 to enable it")
	}
	gateway, err := gatewayClient()
	if err != nil {
		return err
	}
	defer gateway.CloseIdleConnections()
	path, err := socketPath(false)
	if err != nil {
		return err
	}
	home := filepath.Dir(path)
	lock, err := os.OpenFile(filepath.Join(home, "web.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return errors.New("cannot open web listener lock")
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || !privateSecretInput(info) {
		return errors.New("invalid web listener lock")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("cannot acquire web listener lock")
	}

	path = filepath.Join(home, "web.sock")
	if info, err := os.Lstat(path); err == nil {
		if !privateWebSocket(info) || os.Remove(path) != nil {
			return errors.New("cannot replace existing web control socket")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot inspect web control socket")
	}
	control, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return errors.New("cannot bind web control socket")
	}
	// The verified 0700 parent protects the socket before chmod. Track its
	// identity rather than letting Close unlink a replacement at the same path.
	control.SetUnlinkOnClose(false)
	owned, err := os.Lstat(path)
	defer func() {
		_ = control.Close()
		if current, err := os.Lstat(path); err == nil && owned != nil && os.SameFile(owned, current) {
			_ = os.Remove(path)
		}
	}()
	if err != nil || os.Chmod(path, 0600) != nil {
		return errors.New("cannot secure web control socket")
	}
	browser, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("cannot bind web loopback listener")
	}
	defer browser.Close()
	host := net.JoinHostPort("arclet-"+newID()+".localhost", strconv.Itoa(browser.Addr().(*net.TCPAddr).Port))
	auth := newWebAuth(host, time.Now)
	_, rest, ok := strings.Cut(webPageSource, "<style>")
	style, _, closed := strings.Cut(rest, "</style>")
	if !ok || !closed {
		return errors.New("cannot bind web stylesheet policy")
	}
	hash := sha256.Sum256([]byte(style))
	policy := "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) + "'"
	pages := auth.handler(newWebSubmit(auth, gateway))
	webHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		pages.ServeHTTP(w, r)
	})
	controlHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Host != "arclet-web" || r.Method != http.MethodPost || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			http.NotFound(w, r)
			return
		}
		switch r.URL.EscapedPath() {
		case "/login":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, auth.issueCode())
		case "/logout":
			auth.revokeAll()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	server := func(handler http.Handler) *http.Server {
		return &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
			WriteTimeout: 25 * time.Second, IdleTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0),
			BaseContext: func(net.Listener) context.Context { return ctx }}
	}
	webServer, controlServer := server(webHandler), server(controlHandler)
	if _, err := fmt.Fprintln(out, "http://"+host+"/login"); err != nil {
		return errors.New("cannot print web listener URL")
	}
	done := make(chan error, 2)
	go func() { done <- webServer.Serve(browser) }()
	go func() { done <- controlServer.Serve(control) }()
	remaining := 2
	select {
	case <-ctx.Done():
	case <-done:
		remaining--
	}
	_ = webServer.Close()
	_ = controlServer.Close()
	for range remaining {
		<-done
	}
	if ctx.Err() != nil {
		return nil
	}
	return errors.New("web listener stopped unexpectedly")
}
