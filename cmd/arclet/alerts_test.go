package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/NevrLabs/arclet/internal/teams"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	alertsTenant       = "11111111-2222-3333-4444-555555555555"
	alertsApp          = "28:app"
	alertsPeer         = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	alertsConversation = "19:conversation@thread.v2"
	alertsCreated      = "19:created@thread.v2"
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

func runAlertsAddOffline(t *testing.T, name string) error {
	t.Helper()
	var out bytes.Buffer
	return runAlerts(context.Background(), []string{"add", name, "--tenant", alertsTenant, "--app-id", alertsApp,
		"--secret", alertsSecretName, "--conversation-id", alertsConversation}, &out)
}

func addAlertFixture(t *testing.T, name string) {
	t.Helper()
	if err := runAlertsAddOffline(t, name); err != nil {
		t.Fatalf("add fixture: %v", err)
	}
}

func alertCount(t *testing.T, sql string, args ...any) int {
	t.Helper()
	pool := alertsPool(t)
	var count int
	stepMust(t, pool.QueryRow(context.Background(), sql, args...).Scan(&count))
	return count
}

func TestAlertsAddConversationIDWarning(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	var out bytes.Buffer
	err := runAlerts(context.Background(), []string{"add", "main", "--tenant", alertsTenant, "--app-id", alertsApp,
		"--secret", alertsSecretName, "--conversation-id", alertsConversation}, &out)
	if err != nil {
		t.Fatalf("alerts add --conversation-id: %v", err)
	}
	want := "added alert destination main (disabled)\nalerts will go wherever this conversation id points; run `alerts test` to check it\n"
	if out.String() != want {
		t.Fatalf("alerts add --conversation-id output = %q, want exactly %q", out.String(), want)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.delivery_destination WHERE name='main' AND enabled=false`); got != 1 {
		t.Fatalf("disabled destination rows = %d, want 1", got)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.session WHERE id='alert-main'`); got != 1 {
		t.Fatalf("anchor sessions = %d, want 1", got)
	}
}

func TestAlertsAddUserCreateConversationTimeout(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	old := alertsCreateConversation
	defer func() { alertsCreateConversation = old }()
	calls := 0
	hasDeadline := false
	alertsCreateConversation = func(ctx context.Context, pool *pgxpool.Pool, home string, destination teams.Destination, user string) (string, error) {
		calls++
		_, hasDeadline = ctx.Deadline()
		if user != alertsPeer || destination.ConversationID != "" || destination.PeerID != alertsPeer {
			t.Errorf("create input destination = %+v, user %q", destination, user)
		}
		return alertsCreated, nil
	}
	var out bytes.Buffer
	err := runAlerts(context.Background(), []string{"add", "main", "--tenant", alertsTenant, "--app-id", alertsApp,
		"--secret", alertsSecretName, "--user-aad-id", alertsPeer}, &out)
	if err != nil {
		t.Fatalf("alerts add --user-aad-id: %v", err)
	}
	if calls != 1 || !hasDeadline {
		t.Fatalf("CreateConversation calls/deadline = %d/%v, want one bounded caller-owned call", calls, hasDeadline)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.delivery_destination WHERE conversation_id=$1`, alertsCreated); got != 1 {
		t.Fatalf("stored created conversation rows = %d, want 1", got)
	}
}

func TestAlertsAddRefusalsLeaveNoAnchor(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	base := []string{"add", "bad", "--tenant", alertsTenant, "--app-id", alertsApp, "--secret", alertsSecretName, "--conversation-id", alertsConversation}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"off allowlist", append([]string{}, base[:len(base)-2]...), "service_url"},
		{"missing trailing slash", nil, "service_url"},
		{"dot segment", nil, "service_url"},
		{"wildcard peer", nil, "wildcard peer"},
		{"unresolvable secret", nil, "cannot resolve secret"},
	}
	cases[0].args = append(cases[0].args, "--conversation-id", alertsConversation, "--service-url", "https://evil.example/")
	cases[1].args = append([]string{}, base...)
	cases[1].args = append(cases[1].args, "--service-url", "https://smba.trafficmanager.net")
	cases[2].args = append([]string{}, base...)
	cases[2].args = append(cases[2].args, "--service-url", "https://smba.trafficmanager.net/../")
	cases[3].args = []string{"add", "bad", "--tenant", alertsTenant, "--app-id", alertsApp, "--secret", alertsSecretName, "--user-aad-id", "*"}
	cases[4].args = []string{"add", "bad", "--tenant", alertsTenant, "--app-id", alertsApp, "--secret", "missing-secret", "--conversation-id", alertsConversation}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runAlerts(context.Background(), tc.args, &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal = %v, want substring %q", err, tc.want)
			}
			if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.session WHERE id='alert-bad'`); got != 0 {
				t.Fatalf("failed add left alert-bad sessions = %d, want 0", got)
			}
			if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.delivery_destination WHERE name='bad'`); got != 0 {
				t.Fatalf("failed add left destinations = %d, want 0", got)
			}
		})
	}
}

func TestAlertsAddRemoveAdd(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	var out bytes.Buffer
	if err := runAlerts(context.Background(), []string{"remove", "main"}, &out); err != nil {
		t.Fatalf("remove: %v", err)
	}
	for _, sql := range []string{
		`SELECT count(*)::int FROM arclet_core.delivery_destination WHERE name='main'`,
		`SELECT count(*)::int FROM arclet_core.session WHERE id='alert-main'`,
		`SELECT count(*)::int FROM arclet_core.lease WHERE session_id='alert-main'`,
	} {
		if got := alertCount(t, sql); got != 0 {
			t.Fatalf("remove left rows for %s: %d", sql, got)
		}
	}
	if err := runAlertsAddOffline(t, "main"); err != nil {
		t.Fatalf("add after remove: %v", err)
	}
}

func TestAlertsEnableDisableList(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	var out bytes.Buffer
	if err := runAlerts(context.Background(), []string{"enable", "main"}, &out); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.delivery_destination WHERE name='main' AND enabled`); got != 1 {
		t.Fatalf("enabled rows = %d, want 1", got)
	}
	out.Reset()
	if err := runAlerts(context.Background(), []string{"disable", "main"}, &out); err != nil {
		t.Fatalf("disable: %v", err)
	}
	out.Reset()
	if err := runAlerts(context.Background(), []string{"list"}, &out); err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(out.String(), "main\tdisabled") || strings.Contains(out.String(), alertsConversation) || strings.Contains(out.String(), alertsSecretValue) {
		t.Fatalf("list output shape = %q", out.String())
	}
}

func TestAlertsTestTemplateDedupeAndListSentNote(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	oldTimeout, oldInterval := alertsTestTimeout, alertsTestPollInterval
	alertsTestTimeout, alertsTestPollInterval = 30*time.Millisecond, time.Millisecond
	defer func() { alertsTestTimeout, alertsTestPollInterval = oldTimeout, oldInterval }()
	var out bytes.Buffer
	if err := runAlerts(context.Background(), []string{"test", "main", "--key", "fixed-key"}, &out); err != nil {
		t.Fatalf("alerts test: %v", err)
	}
	pool := alertsPool(t)
	var id int64
	stepMust(t, pool.QueryRow(context.Background(), `SELECT id FROM arclet_core.delivery_receipt`).Scan(&id))
	exact := fmt.Sprintf("[arclet #%d operator] arclet alerts test: destination main, nonce fixed-key. Test message; no action needed.", id)
	if !strings.Contains(out.String(), exact) || !strings.Contains(out.String(), "state queued") {
		t.Fatalf("alerts test output = %q, want exact template %q and queued state", out.String(), exact)
	}
	var opKey string
	stepMust(t, pool.QueryRow(context.Background(), `SELECT op_key FROM arclet_core.delivery_receipt WHERE id=$1`, id).Scan(&opKey))
	var destination int64
	stepMust(t, pool.QueryRow(context.Background(), `SELECT id FROM arclet_core.delivery_destination WHERE name='main'`).Scan(&destination))
	wantKey := fmt.Sprintf(`["operator", %d, "fixed-key"]`, destination)
	if opKey != wantKey {
		t.Fatalf("operator op_key = %q, want %q", opKey, wantKey)
	}
	out.Reset()
	if err := runAlerts(context.Background(), []string{"test", "main", "--key", "fixed-key"}, &out); err != nil {
		t.Fatalf("repeated alerts test: %v", err)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.delivery_receipt`); got != 1 {
		t.Fatalf("repeated --key receipts = %d, want 1", got)
	}
	_, err := pool.Exec(context.Background(), `UPDATE arclet_core.delivery_receipt SET state='sent', reason=NULL, platform_message_id='28:ack' WHERE id=$1`, id)
	stepMust(t, err)
	out.Reset()
	if err := runAlerts(context.Background(), []string{"list"}, &out); err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(out.String(), "accepted by Teams; not confirmed delivered (no read-back in S21a)") {
		t.Fatalf("sent list note missing: %q", out.String())
	}
}

func TestAlertsResendPayloadInvalidKeyUnconsumed(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	pool := alertsPool(t)
	e := &engine.Engine{Pool: pool}
	id, inserted, err := e.QueueAlertTest(context.Background(), "main", "bad-body")
	stepMust(t, err)
	if !inserted {
		t.Fatal("test insert was not new")
	}
	_, err = pool.Exec(context.Background(), `UPDATE arclet_core.delivery_receipt SET state='failed', reason='payload_invalid' WHERE id=$1`, id)
	stepMust(t, err)
	var out bytes.Buffer
	err = runAlerts(context.Background(), []string{"resend", fmt.Sprint(id)}, &out)
	if err == nil || !strings.Contains(err.Error(), "payload_invalid") {
		t.Fatalf("payload_invalid resend = %v, want explicit refusal", err)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.delivery_receipt WHERE op_key=jsonb_build_array('resend', $1::bigint)::text`, id); got != 0 {
		t.Fatalf("payload_invalid resend consumed its key: rows %d", got)
	}
	_, err = pool.Exec(context.Background(), `UPDATE arclet_core.delivery_receipt SET reason='route_disabled' WHERE id=$1`, id)
	stepMust(t, err)
	out.Reset()
	if err := runAlerts(context.Background(), []string{"resend", fmt.Sprint(id)}, &out); err != nil {
		t.Fatalf("resend after payload fix: %v", err)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.delivery_receipt WHERE op_key=jsonb_build_array('resend', $1::bigint)::text`, id); got != 1 {
		t.Fatalf("resend rows = %d, want 1", got)
	}
	if err := runAlerts(context.Background(), []string{"resend", fmt.Sprint(id)}, &out); err == nil {
		t.Fatal("second resend accepted")
	}
}

func TestAlertsAttachDetach(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	pool := alertsPool(t)
	e := &engine.Engine{Pool: pool}
	stepMust(t, e.CreateSession(context.Background(), "ordinary"))
	at := time.Now().Add(time.Hour)
	schedule, err := e.AddSchedule(context.Background(), "ordinary", "nightly", "hello", "", "UTC", &at)
	stepMust(t, err)
	var out bytes.Buffer
	if err := runAlerts(context.Background(), []string{"attach", "--schedule", fmt.Sprint(schedule), "main"}, &out); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.schedule WHERE id=$1 AND destination_id IS NOT NULL`, schedule); got != 1 {
		t.Fatalf("attached schedules = %d, want 1", got)
	}
	if err := runAlerts(context.Background(), []string{"detach", "--schedule", fmt.Sprint(schedule)}, &out); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if got := alertCount(t, `SELECT count(*)::int FROM arclet_core.schedule WHERE id=$1 AND destination_id IS NULL`, schedule); got != 1 {
		t.Fatalf("detached schedules = %d, want 1", got)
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

func TestAlertsGatewaySwitchAndStartupValidation(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	pool := alertsPool(t)
	gatewayEngine := func() *engine.Engine {
		return &engine.Engine{Pool: pool, Runtime: newID(), Lim: engine.DefaultLimits, Tools: map[string]engine.Tool{}}
	}
	id, _, err := gatewayEngine().QueueAlertTest(context.Background(), "main", "gateway")
	stepMust(t, err)
	_, err = pool.Exec(context.Background(), `UPDATE arclet_core.delivery_destination SET enabled=true`)
	stepMust(t, err)

	t.Run("off builds no transport", func(t *testing.T) {
		unsetEnv(t, "ARCLET_TEAMS_ALERTS")
		oldFactory := newTeamsAlertsTransport
		defer func() { newTeamsAlertsTransport = oldFactory }()
		calls := 0
		newTeamsAlertsTransport = func(ctx context.Context, e *engine.Engine, home string) (engine.MessagingTransport, error) {
			calls++
			return oldFactory(ctx, e, home)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- serveGateway(ctx, gatewayEngine(), modelCatalog{}, false) }()
		time.Sleep(300 * time.Millisecond)
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("serve off: %v", err)
		}
		if calls != 0 {
			t.Fatalf("switch off built %d Teams transports", calls)
		}
	})

	t.Run("on dispatches through injected transport", func(t *testing.T) {
		t.Setenv("ARCLET_TEAMS_ALERTS", "1")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		fake := &b6Fake{}
		go func() { done <- serveGateway(ctx, gatewayEngine(), modelCatalog{}, false, fake) }()
		stepWait(t, "alert dispatch", func() bool { return len(fake.observed("create")) == 1 })
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("serve on: %v", err)
		}
		_ = id
	})

	t.Run("literal two refuses startup", func(t *testing.T) {
		t.Setenv("ARCLET_TEAMS_ALERTS", "2")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := serveGateway(ctx, gatewayEngine(), modelCatalog{}, false); err == nil || !strings.Contains(err.Error(), "ARCLET_TEAMS_ALERTS must be 0 or 1") {
			t.Fatalf("ARCLET_TEAMS_ALERTS=2 startup error = %v", err)
		}
	})

	t.Run("invalid enabled destination refuses startup", func(t *testing.T) {
		_, err := pool.Exec(context.Background(), `UPDATE arclet_core.delivery_destination SET service_url='https://evil.example/'`)
		stepMust(t, err)
		t.Setenv("ARCLET_TEAMS_ALERTS", "1")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := serveGateway(ctx, gatewayEngine(), modelCatalog{}, false); err == nil || !strings.Contains(err.Error(), "enabled destination is invalid") {
			t.Fatalf("invalid enabled destination startup error = %v", err)
		}
	})
}

func TestDoctorTeamsAlertsLinesAndZeroHTTP(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	checks := doctorChecks(context.Background())
	if c := findCheck(t, checks, "teams_alerts"); c.err != errRunTestsOff || c.info != "ARCLET_TEAMS_ALERTS is not enabled" {
		t.Fatalf("switch-off doctor check = %+v", c)
	}
	var doctorOut bytes.Buffer
	_ = runDoctor(context.Background(), &doctorOut)
	if !strings.Contains(doctorOut.String(), "OFF   teams_alerts ARCLET_TEAMS_ALERTS is not enabled\n") {
		t.Fatalf("switch-off doctor line missing in %q", doctorOut.String())
	}
	var out bytes.Buffer
	if err := runAlerts(context.Background(), []string{"enable", "main"}, &out); err != nil {
		t.Fatalf("enable: %v", err)
	}
	checks = doctorChecks(context.Background())
	if c := findCheck(t, checks, "teams_alerts"); c.err == nil || c.err.Error() != "destination enabled but the switch is off here" {
		t.Fatalf("enabled-while-off doctor check = %+v", c)
	}
	doctorOut.Reset()
	_ = runDoctor(context.Background(), &doctorOut)
	if !strings.Contains(doctorOut.String(), "FAIL  teams_alerts: destination enabled but the switch is off here\n") {
		t.Fatalf("enabled-while-off doctor line missing in %q", doctorOut.String())
	}

	t.Setenv("ARCLET_TEAMS_ALERTS", "1")
	var requests atomic.Int32
	oldTransport := http.DefaultTransport
	http.DefaultTransport = roundTripCounter{next: oldTransport, count: &requests}
	defer func() { http.DefaultTransport = oldTransport }()
	checks = doctorChecks(context.Background())
	if c := findCheck(t, checks, "teams_alerts/config"); c.err != nil {
		t.Fatalf("config check = %+v", c)
	}
	if c := findCheck(t, checks, "teams_alerts/secret"); c.err != nil || c.info != alertsSecretName+" bound" {
		t.Fatalf("secret check = %+v", c)
	}
	if c := findCheck(t, checks, "teams_alerts/queue"); c.err != nil {
		t.Fatalf("queue check = %+v", c)
	}
	doctorOut.Reset()
	_ = runDoctor(context.Background(), &doctorOut)
	for _, line := range []string{
		"OK    teams_alerts/config 1 destinations, 1 enabled\n",
		"OK    teams_alerts/secret teams-test-secret bound\n",
		"OK    teams_alerts/queue queued 0, failed 0, oldest queued none\n",
	} {
		if !strings.Contains(doctorOut.String(), line) {
			t.Fatalf("doctor OK line %q missing in %q", line, doctorOut.String())
		}
	}
	out.Reset()
	if err := runAlerts(context.Background(), []string{"list"}, &out); err != nil {
		t.Fatalf("list with switch off-network fixture: %v", err)
	}
	oldTimeout, oldInterval := alertsTestTimeout, alertsTestPollInterval
	alertsTestTimeout, alertsTestPollInterval = 10*time.Millisecond, time.Millisecond
	defer func() { alertsTestTimeout, alertsTestPollInterval = oldTimeout, oldInterval }()
	if err := runAlerts(context.Background(), []string{"test", "main", "--key", "offline"}, &out); err != nil {
		t.Fatalf("test with switch off-network fixture: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("doctor/list/test made %d HTTP requests, want zero", requests.Load())
	}
}

type roundTripCounter struct {
	next  http.RoundTripper
	count *atomic.Int32
}

func (r roundTripCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	r.count.Add(1)
	return r.next.RoundTrip(req)
}

func TestAlertsEngineLookupPerSend(t *testing.T) {
	home := alertsTestHome(t)
	seedAlertsSecret(t, home)
	addAlertFixture(t, "main")
	pool := alertsPool(t)
	destination, err := engine.LookupAlertDestination(context.Background(), pool, alertsApp, alertsConversation)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if destination.Name != "main" || destination.Enabled {
		t.Fatalf("lookup destination = %+v", destination)
	}
	_, err = engine.LookupAlertDestination(context.Background(), pool, alertsApp, "19:missing@thread.v2")
	if !errors.Is(err, engine.ErrNoAlertDestination) {
		t.Fatalf("missing lookup error = %v", err)
	}
}
