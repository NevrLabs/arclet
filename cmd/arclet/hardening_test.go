package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestShowSanitizesStateAndRequest(t *testing.T) {
	var out strings.Builder
	show(&out, turn{State: "ready\x1b", Request: "\u202eabc\x7f"})
	if got, want := out.String(), "Arclet: ready (abc)\n"; got != want {
		t.Errorf("show output = %q, want %q", got, want)
	}
}

func TestChatSkipsInvalidHistoryRequest(t *testing.T) {
	// A pre-hardening or incompatible gateway can still return a malformed ID.
	home, err := os.MkdirTemp("", "arclet-chat-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("ARCLET_HOME", home)
	ln, err := net.Listen("unix", filepath.Join(home, "gateway.sock"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /session/default", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"request":"bad/request","prompt":"fixture","state":"ready"}]`)
	})
	server := &http.Server{Handler: mux}
	defer server.Close()
	go server.Serve(ln)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var out strings.Builder
	if err := run(ctx, []string{"chat"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("chat did not skip waiting on an invalid history ID: %v", err)
	}
	if !strings.HasSuffix(out.String(), "> ") {
		t.Fatal("chat did not reach the input prompt")
	}
}
