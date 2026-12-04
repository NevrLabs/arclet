package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NevrLabs/arclet/internal/secrets"
)

func TestDoctorNamedResponses(t *testing.T) {
	home := doctorHome(t)
	pinDoctorEnv(t, home)
	t.Setenv("ARCLET_DSN", doctorTestDB(t, true))
	stepMust(t, secrets.InitKey(home))
	var requests atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer peer.Close()
	t.Setenv("ARCLET_ENDPOINT", peer.URL+"/v1/chat/completions")
	t.Setenv("ARCLET_MODEL", "fixture")
	if c := findCheck(t, doctorChecks(t.Context()), "provider"); c.err != nil {
		t.Fatalf("legacy provider control: %v", c.err)
	}
	for _, name := range []string{"ARCLET_ENDPOINT", "ARCLET_MODEL", "ARCLET_PROVIDER_SECRET"} {
		stepMust(t, os.Unsetenv(name))
	}
	catalog := filepath.Join(home, "models.json")
	raw := `{"default":{"provider":"direct","model":"fixture"},"providers":[{"id":"direct","wire":"openai-responses","base_url":"` + peer.URL + `/v1","models":[{"id":"fixture","label":"Fixture","context_tokens":8192}]}]}`
	stepMust(t, os.WriteFile(catalog, []byte(raw), 0600))
	t.Setenv("ARCLET_MODELS", catalog)
	checks := doctorChecks(t.Context())
	if c := findCheck(t, checks, "provider"); c.err != nil || c.info != "1 providers, 1 models, default direct/fixture" {
		t.Fatalf("valid named provider: %+v", c)
	}
	if c := findCheck(t, checks, "provider secret"); c.err != nil || c.info != "checked with named catalog" {
		t.Fatalf("keyless named provider diagnostic: %+v", c)
	}
	if c := findCheck(t, checks, "redaction"); c.err != nil || c.info != "0 stored value(s) under 8 bytes" {
		t.Fatalf("named provider redaction diagnostic: %+v", c)
	}

	t.Run("conflicting legacy setting", func(t *testing.T) {
		t.Setenv("ARCLET_ENDPOINT", "") // Presence, not content, conflicts with named mode.
		c := findCheck(t, doctorChecks(t.Context()), "provider")
		if err := databaseCommand(t.Context(), "serve"); c.err == nil || err == nil || c.err.Error() != err.Error() || !strings.Contains(err.Error(), "mutually exclusive") {
			t.Fatal("doctor and serve did not agree on the mode conflict")
		}
	})
	t.Run("database-unreachable", func(t *testing.T) {
		bound := strings.Replace(raw, `"models":`, `"secret_name":"fixture","models":`, 1)
		path := filepath.Join(home, "bound-models.json")
		stepMust(t, os.WriteFile(path, []byte(bound), 0600))
		t.Setenv("ARCLET_MODELS", path)
		t.Setenv("ARCLET_DSN", "postgres://arclet@/none?sslmode=disable&host="+url.QueryEscape(filepath.Join(home, "missing")))
		checks := doctorChecks(t.Context())
		if c := findCheck(t, checks, "database"); c.err == nil || c.err == errSkipped {
			t.Fatalf("database check did not report the outage: %+v", c)
		}
		if c := findCheck(t, checks, "provider"); c.err != errSkipped {
			t.Errorf("provider check after database failure = %v, want skipped", c.err)
		}
		if c := findCheck(t, checks, "provider secret"); c.err != errSkipped {
			t.Errorf("provider secret check after database failure = %v, want skipped", c.err)
		}
	})
	t.Run("invalid catalog", func(t *testing.T) {
		t.Setenv("ARCLET_MODELS", "")
		checks := doctorChecks(t.Context())
		if findCheck(t, checks, "provider").err != errModelConfig || findCheck(t, checks, "provider secret").err != errSkipped {
			t.Fatal("invalid named catalog did not fail closed")
		}
	})
	if requests.Load() != 0 {
		t.Fatal("offline provider checks sent a request")
	}
}
