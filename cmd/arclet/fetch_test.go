package main

import (
	"os"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/tools"
)

func TestWebFetchOffByDefault(t *testing.T) {
	unsetEnv(t, "ARCLET_WEB_FETCH")
	e := &engine.Engine{}
	if err := registerWebFetch(e); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Tools[tools.WebFetchName]; ok {
		t.Fatal("web_fetch registered without ARCLET_WEB_FETCH=1")
	}
	t.Setenv("ARCLET_WEB_FETCH", "0")
	if err := registerWebFetch(e); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Tools[tools.WebFetchName]; ok {
		t.Fatal("web_fetch registered with ARCLET_WEB_FETCH=0")
	}
}

func TestWebFetchRefusesOtherValues(t *testing.T) {
	for _, value := range []string{"", "yes", "2"} {
		t.Setenv("ARCLET_WEB_FETCH", value)
		if err := registerWebFetch(&engine.Engine{}); err == nil {
			t.Errorf("ARCLET_WEB_FETCH=%q accepted", value)
		}
	}
}

func TestWebFetchRegistersWhenEnabled(t *testing.T) {
	t.Setenv("ARCLET_WEB_FETCH", "1")
	e := &engine.Engine{}
	if err := registerWebFetch(e); err != nil {
		t.Fatal(err)
	}
	tool, ok := e.Tools[tools.WebFetchName]
	if !ok || tool.Replay != "safe" {
		t.Fatalf("web_fetch = %+v, registered %v", tool, ok)
	}
	if err := registerWebFetch(e); err == nil {
		t.Fatal("second registration did not collide")
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	value, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if ok {
			os.Setenv(key, value)
		}
	})
}
