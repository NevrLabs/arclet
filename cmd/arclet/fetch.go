package main

import (
	"errors"
	"os"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/tools"
)

// registerWebFetch opts the gateway into the web_fetch tool. It is off unless
// ARCLET_WEB_FETCH=1; any other explicit value refuses startup.
func registerWebFetch(e *engine.Engine) error {
	flag, set := os.LookupEnv("ARCLET_WEB_FETCH")
	if set && flag != "0" && flag != "1" {
		return errors.New("ARCLET_WEB_FETCH must be 0 or 1")
	}
	if flag != "1" {
		return nil
	}
	if _, exists := e.Tools[tools.WebFetchName]; exists {
		return errors.New("web_fetch tool name collision")
	}
	if e.Tools == nil {
		e.Tools = make(map[string]engine.Tool)
	}
	e.Tools[tools.WebFetchName] = tools.WebFetch()
	return nil
}
