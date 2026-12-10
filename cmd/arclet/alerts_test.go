package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	alertsTenant       = "11111111-2222-3333-4444-555555555555"
	alertsApp          = "28:app"
	alertsPeer         = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	alertsConversation = "19:conversation@thread.v2"
	alertsSecretName   = "teams-test-secret"
	alertsSecretValue  = "teams-client-secret-fixture"
)

func alertsTestHome(t *testing.T) string {
	t.Helper()
	home := doctorHome(t)
	pinDoctorEnv(t, home)
	t.Setenv("ARCLET_DSN", doctorTestDB(t, true))
	stepMust(t, secrets.InitKey(home))
	unsetEnv(t, "ARCLET_TEAMS_ALERTS")
	return home
}

func alertsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := engine.Connect(context.Background(), os.Getenv("ARCLET_DSN"), engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func seedAlertsSecret(t *testing.T, home string) {
	t.Helper()
	pool := alertsPool(t)
	key, err := secrets.ReadKey(home)
	stepMust(t, err)
	defer clear(key)
	origin, err := secrets.ParseProviderOrigin("https://login.microsoftonline.com", false)
	stepMust(t, err)
	stepMust(t, secrets.Set(context.Background(), pool, key, alertsSecretName, origin, []byte(alertsSecretValue)))
}

func TestAlertsAddConversationIDWarning(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	var out bytes.Buffer
	_ = runAlerts(context.Background(), []string{"add", "main", "--tenant", alertsTenant, "--app-id", alertsApp,
		"--secret", alertsSecretName, "--user-aad-id", alertsPeer, "--conversation-id", alertsConversation}, &out)
	warning := "alerts will go wherever this conversation id points; run `alerts test` to check it"
	if !strings.Contains(out.String(), warning) {
		t.Fatalf("alerts add --conversation-id warning = %q, want %q", out.String(), warning)
	}
}

func TestAlertsSwitchControls(t *testing.T) {
	unsetEnv(t, "ARCLET_TEAMS_ALERTS")
	on, err := teamsAlertsSwitch()
	if err != nil || on {
		t.Fatalf("unset switch = (%v, %v), want off without error", on, err)
	}
	for _, value := range []string{"0", "1"} {
		t.Setenv("ARCLET_TEAMS_ALERTS", value)
		got, err := teamsAlertsSwitch()
		if err != nil || got != (value == "1") {
			t.Fatalf("switch %q = (%v, %v)", value, got, err)
		}
	}
	for _, value := range []string{"", "2", "yes"} {
		t.Setenv("ARCLET_TEAMS_ALERTS", value)
		if got, err := teamsAlertsSwitch(); err == nil || got {
			t.Fatalf("switch %q = (%v, %v), want refusal", value, got, err)
		}
	}
}
