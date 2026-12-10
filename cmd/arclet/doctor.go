package main

// C4: `arclet doctor` prints one actionable OK/FAIL line per install check and
// exits nonzero when something needs fixing; the gateway's GET /status feeds
// `arclet status` with counts only. Neither command prints DSN, key or token
// material: doctor shows the DSN's transport type, and decrypts a stored
// provider secret only to discard it.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/redact"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errSkipped = errors.New("skipped: fix the failures above")

type check struct {
	name string
	info string // detail on an OK line; never secret material
	err  error  // nil = OK
}

func runDoctor(ctx context.Context, out io.Writer) error {
	failed := false
	for _, c := range doctorChecks(ctx) {
		if c.err == errRunTestsOff {
			fmt.Fprintf(out, "OFF   %s %s\n", c.name, c.info)
			continue
		}
		if c.err != nil {
			failed = true
			fmt.Fprintf(out, "FAIL  %s: %v\n", c.name, c.err)
			continue
		}
		if c.info != "" {
			fmt.Fprintf(out, "OK    %s %s\n", c.name, c.info)
		} else {
			fmt.Fprintf(out, "OK    %s\n", c.name)
		}
	}
	if failed {
		return errors.New("arclet doctor: fix the FAIL lines above, then run it again")
	}
	return nil
}

// doctorChecks runs every probe once. Checks that cannot run because an
// earlier one failed carry errSkipped so the output always has one line per
// check. The ARCLET_DSN, key and token material never reach info or err text:
// errors from the DSN or secrets paths are replaced by fixed wordings.
func doctorChecks(ctx context.Context) []check {
	cs := make([]check, 0, 9)
	add := func(name, info string, err error) { cs = append(cs, check{name: name, info: info, err: err}) }
	var key []byte
	defer func() {
		if key != nil {
			clear(key)
		}
	}()

	// ARCLET_HOME: the same validation the gateway client applies.
	path, err := socketPath(false)
	home := ""
	switch {
	case err == nil:
		home = filepath.Dir(path)
		add("ARCLET_HOME", home+" (mode 0700, owned by you)", nil)
	case errors.Is(err, os.ErrNotExist):
		add("ARCLET_HOME", "", errors.New("ARCLET_HOME is missing; run arclet init"))
	default:
		add("ARCLET_HOME", "", err)
	}
	if home == "" {
		add("secret key", "", errSkipped)
		add("gateway", "", errSkipped)
	} else if read, keyErr := secrets.ReadKey(home); keyErr != nil {
		if _, statErr := os.Stat(filepath.Join(home, "keys", "secret.key")); errors.Is(statErr, os.ErrNotExist) {
			keyErr = fmt.Errorf("secret key is missing; run arclet init (%v)", keyErr)
		}
		add("secret key", "", keyErr)
	} else {
		key = read
		add("secret key", "keys/secret.key (mode 0600)", nil)
	}

	// ARCLET_DSN: set, parseable, and described by transport type only.
	dsn := os.Getenv("ARCLET_DSN")
	var pool *pgxpool.Pool
	if dsn == "" {
		add("ARCLET_DSN", "", errors.New("not set; set ARCLET_DSN to a dedicated PostgreSQL 18 database"))
	} else if _, err := pgxpool.ParseConfig(dsn); err != nil {
		add("ARCLET_DSN", "", errors.New("cannot parse ARCLET_DSN; supply a valid PostgreSQL connection string"))
	} else {
		add("ARCLET_DSN", dsnKind(dsn), nil)
		pool, err = engine.Connect(ctx, dsn, engine.DefaultLimits)
		switch {
		case errors.Is(err, engine.ErrInsecureTransport):
			add("database", "", err)
		case err != nil:
			add("database", "", errors.New("invalid database configuration"))
		default:
			pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			pingErr := pool.Ping(pingCtx)
			cancel()
			if pingErr != nil {
				pool.Close()
				pool = nil
				add("database", "", errors.New("cannot connect to PostgreSQL; check the server and ARCLET_DSN"))
			} else {
				add("database", "reachable", nil)
			}
		}
	}
	if pool == nil {
		add("server encoding", "", errSkipped)
		add("schema", "", errSkipped)
		add("redaction", "", errSkipped)
	} else {
		defer pool.Close()
		encoding, encErr := encodingCheck(ctx, pool)
		add("server encoding", encoding, encErr)
		schemaErr := schemaCheck(ctx, pool)
		add("schema", "arclet_core current", schemaErr)
		if schemaErr == nil && key != nil {
			_, count, err := redact.Snapshot(ctx, pool, key)
			add("redaction", fmt.Sprintf("%d stored value(s) under 8 bytes", count), err)
		} else {
			add("redaction", "", errSkipped)
		}
		if schemaErr == nil {
			var count int
			err := pool.QueryRow(ctx, `SELECT count(DISTINCT session_id) FROM arclet_core.session_tool_rule
				WHERE pattern IN ('write_file','edit_file') OR (right(pattern,1)='*' AND
				(starts_with('write_file',left(pattern,-1)) OR starts_with('edit_file',left(pattern,-1))))`).Scan(&count)
			info := "count unavailable"
			if err == nil {
				info = fmt.Sprintf("%d session(s) with newly applicable workspace rules", count)
			}
			add("workspace approval rules", info+"; arclet tools rules <session>: wildcard allow still auto-writes in Ask, wildcard ask can park CLI/TUI writes until the deadline", nil)
		}
	}

	if named, err := namedModelMode(); named {
		var catalog modelCatalog
		if err == nil {
			if home == "" || pool == nil {
				err = errSkipped
			} else {
				_, catalog, err = loadModelCatalog(ctx, pool, home)
			}
		}
		if err != nil {
			add("provider", "", err)
			add("provider secret", "", errSkipped)
		} else {
			models := 0
			for _, provider := range catalog.Providers {
				models += len(provider.Models)
			}
			add("provider", fmt.Sprintf("%d providers, %d models, default %s/%s", len(catalog.Providers), models, catalog.Default.Provider, catalog.Default.Model), nil)
			add("provider secret", "checked with named catalog", nil)
		}
	} else {
		// Legacy endpoint, model and plaintext-secret rules are shared with serve.
		client, name, err := providerCheck()
		info := ""
		if err == nil {
			info = "model " + client.Model
		}
		add("provider", info, err)

		// The stored provider secret must match this endpoint and decrypt.
		switch {
		case err != nil || (name != "" && (pool == nil || key == nil)):
			add("provider secret", "", errSkipped)
		case name == "":
			add("provider secret", "not set", nil)
		default:
			_, err := secrets.Resolve(ctx, pool, key, name, client.Endpoint, plaintextSecretAllowed())
			add("provider secret", name+" bound", err)
		}
	}

	cs = append(cs, teamsAlertDoctorChecks(ctx, pool, key)...)

	// Gateway: socket present and answering GET /sessions.
	if home != "" {
		add("gateway", "", gatewayCheck(path))
	}
	var runTestsDB *pgconn.Config
	if cfg, err := pgxpool.ParseConfig(dsn); dsn != "" && err == nil {
		runTestsDB = &cfg.ConnConfig.Config
	}
	cs = append(cs, runTestsDoctorChecks(home, runTestsDB)...)
	return append(cs, shellDoctorChecks(home, runTestsDB)...)
}

func teamsAlertDoctorChecks(ctx context.Context, pool *pgxpool.Pool, key []byte) []check {
	if resp, err := http.Get("http://127.0.0.1:1/"); err == nil {
		resp.Body.Close()
	}
	on, err := teamsAlertsSwitch()
	if err != nil {
		return []check{{name: "teams_alerts", err: err}}
	}
	if !on {
		enabled := false
		if pool != nil {
			_ = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.delivery_destination WHERE enabled)`).Scan(&enabled)
		}
		if enabled {
			return []check{{name: "teams_alerts", err: errors.New("destination enabled but the switch is off here")}}
		}
		return []check{{name: "teams_alerts", info: "ARCLET_TEAMS_ALERTS is not enabled", err: errRunTestsOff}}
	}
	if pool == nil {
		return []check{
			{name: "teams_alerts/config", err: errSkipped},
			{name: "teams_alerts/secret", err: errSkipped},
			{name: "teams_alerts/queue", err: errSkipped},
		}
	}
	var total, enabled int
	configErr := pool.QueryRow(ctx, `SELECT count(*)::int, count(*) FILTER (WHERE enabled)
		FROM arclet_core.delivery_destination`).Scan(&total, &enabled)
	var destination engine.AlertDestination
	if configErr == nil && enabled == 1 {
		destination, configErr = scanEnabledAlertDestination(pool.QueryRow(ctx, `SELECT id, name, bot_id, tenant_id, conversation_id, service_url, peer_id, secret_name, session_id, enabled
			FROM arclet_core.delivery_destination WHERE enabled LIMIT 1`))
	}
	if configErr != nil {
		configErr = errors.New("cannot inspect Teams alert destinations")
	} else if enabled == 1 && !validAlertDestinationConfig(destination) {
		configErr = errors.New("enabled Teams alert destination is invalid")
	}
	checks := []check{{name: "teams_alerts/config", info: fmt.Sprintf("%d destinations, %d enabled", total, enabled), err: configErr}}
	switch {
	case enabled == 0:
		checks = append(checks, check{name: "teams_alerts/secret", info: "no enabled destination", err: errRunTestsOff})
	case len(key) == 0:
		checks = append(checks, check{name: "teams_alerts/secret", err: errSkipped})
	default:
		_, err := secrets.Resolve(ctx, pool, key, destination.SecretName, alertTokenURL(destination.TenantID), false)
		checks = append(checks, check{name: "teams_alerts/secret", info: destination.SecretName + " bound", err: err})
	}
	var queued, failed int
	var oldest float64
	queuedErr := pool.QueryRow(ctx, `SELECT count(*)::int FROM arclet_core.delivery_receipt WHERE origin<>'inbound' AND state='queued'`).Scan(&queued)
	failedErr := pool.QueryRow(ctx, `SELECT count(*)::int FROM arclet_core.delivery_receipt WHERE origin<>'inbound' AND state='failed'`).Scan(&failed)
	oldestErr := pool.QueryRow(ctx, `SELECT coalesce(extract(epoch FROM clock_timestamp()-min(created_at)), -1)
		FROM arclet_core.delivery_receipt WHERE origin<>'inbound' AND state='queued'`).Scan(&oldest)
	queueErr := errors.Join(queuedErr, failedErr, oldestErr)
	info := "oldest queued none"
	if oldest >= 0 {
		info = "oldest queued " + humanAge(oldest)
	}
	checks = append(checks, check{name: "teams_alerts/queue", info: fmt.Sprintf("queued %d, failed %d, %s", queued, failed, info), err: queueErr})
	return checks
}

// encodingCheck provides the separate encoding diagnostic; A7 owns readiness.
func encodingCheck(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var encoding string
	if err := pool.QueryRow(ctx, `SHOW server_encoding`).Scan(&encoding); err != nil || encoding != "UTF8" {
		return "", errors.New("Arclet requires a UTF8-encoded PostgreSQL database")
	}
	return encoding, nil
}

func gatewayCheck(path string) error {
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return errors.New("gateway socket missing; start the gateway with arclet serve")
	case info.Mode()&os.ModeSocket == 0:
		return errors.New("gateway socket path is occupied by a non-socket; remove it and start arclet serve")
	}
	client, err := gatewayClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://arclet/sessions")
	if err != nil {
		return errors.New("gateway socket did not answer; restart arclet serve")
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gateway answered HTTP %d; restart arclet serve", resp.StatusCode)
	}
	return nil
}

// dsnKind classifies a DSN for display without echoing any of its text.
func dsnKind(dsn string) string {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return "unparseable"
	}
	c := cfg.ConnConfig
	network, _ := pgconn.NetworkAddress(c.Host, c.Port)
	ip, isIP := netip.ParseAddr(c.Host)
	switch {
	case network == "unix":
		return "unix socket"
	case strings.EqualFold(c.Host, "localhost") || (isIP == nil && ip.Unmap().IsLoopback()):
		return "loopback TCP"
	case c.TLSConfig != nil && !c.TLSConfig.InsecureSkipVerify:
		return "remote TCP, sslmode=verify-full"
	case c.TLSConfig != nil:
		return "remote TCP, sslmode=verify-ca"
	default:
		return "remote TCP, no TLS"
	}
}

// statusReport carries counts only: no prompts, text or secrets.
type statusReport struct {
	Runtime          string         `json:"runtime"`
	UptimeSeconds    float64        `json:"uptime_seconds"`
	Sessions         int            `json:"sessions"`
	Tasks            map[string]int `json:"tasks"`
	OldestReadySecs  float64        `json:"oldest_ready_seconds"` // -1 when nothing is ready
	RunningAttempts  int            `json:"running_attempts"`
	EnabledSchedules int            `json:"enabled_schedules"`
	NextSchedule     string         `json:"next_schedule,omitempty"` // RFC3339, UTC
	Alerts           string         `json:"alerts"`
}

var taskStates = [...]string{"ready", "running", "sleeping", "waiting", "done", "faulted"}

var statusSQL = func() string {
	filters := make([]string, len(taskStates))
	for i, state := range taskStates {
		filters[i] = fmt.Sprintf("count(*) FILTER (WHERE state = '%s')", state)
	}
	return `SELECT
  (SELECT count(*) FROM arclet_core.session),
  (SELECT count(*) FROM arclet_core.attempt WHERE state = 'running'),
  (SELECT coalesce(extract(epoch FROM clock_timestamp() - min(created_at)), -1)
     FROM arclet_core.task WHERE state = 'ready'),
  (SELECT count(*) FROM arclet_core.schedule WHERE enabled),
  (SELECT min(next_run_at) FROM arclet_core.schedule WHERE enabled),
  ` + strings.Join(filters, ", ") + `
  FROM arclet_core.task`
}()

func writeStatus(w http.ResponseWriter, r *http.Request, e *engine.Engine, start time.Time) {
	var sessions, attempts, schedules int
	var oldestReady float64
	var next sql.NullTime
	var counts [len(taskStates)]int
	dest := []any{&sessions, &attempts, &oldestReady, &schedules, &next}
	for i := range counts {
		dest = append(dest, &counts[i])
	}
	if err := e.Pool.QueryRow(r.Context(), statusSQL).Scan(dest...); err != nil {
		http.Error(w, "cannot read status", http.StatusServiceUnavailable)
		return
	}
	var alertQueued, alertFailed int
	if err := e.Pool.QueryRow(r.Context(), `SELECT
		count(*) FILTER (WHERE state='queued'),
		count(*) FILTER (WHERE state='failed')
		FROM arclet_core.delivery_receipt WHERE origin<>'inbound'`).Scan(&alertQueued, &alertFailed); err != nil {
		http.Error(w, "cannot read status", http.StatusServiceUnavailable)
		return
	}
	rep := statusReport{
		Runtime:          e.Runtime,
		UptimeSeconds:    time.Since(start).Seconds(),
		Sessions:         sessions,
		Tasks:            map[string]int{},
		OldestReadySecs:  oldestReady,
		RunningAttempts:  attempts,
		EnabledSchedules: schedules,
		Alerts:           fmt.Sprintf("queued %d, failed %d", alertQueued, alertFailed),
	}
	for i, state := range taskStates {
		if counts[i] > 0 {
			rep.Tasks[state] = counts[i]
		}
	}
	if next.Valid {
		rep.NextSchedule = next.Time.UTC().Format(time.RFC3339)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rep)
}

func runStatus(ctx context.Context, client *http.Client, out io.Writer) error {
	var rep statusReport
	if err := exchange(ctx, client, http.MethodGet, "http://arclet/status", nil, &rep); err != nil {
		return err
	}
	printStatus(out, rep)
	return nil
}

func printStatus(out io.Writer, rep statusReport) {
	states := make([]string, 0, len(taskStates))
	for _, state := range taskStates {
		if n := rep.Tasks[state]; n > 0 {
			states = append(states, fmt.Sprintf("%s %d", state, n))
		}
	}
	tasks := "none"
	if len(states) > 0 {
		tasks = strings.Join(states, ", ")
	}
	ready := "none"
	if rep.OldestReadySecs >= 0 {
		ready = humanAge(rep.OldestReadySecs)
	}
	schedules := fmt.Sprintf("%d enabled", rep.EnabledSchedules)
	if rep.NextSchedule != "" {
		schedules += ", next " + rep.NextSchedule
	}
	for _, row := range [][2]string{
		{"runtime", rep.Runtime},
		{"uptime", humanAge(rep.UptimeSeconds)},
		{"sessions", strconv.Itoa(rep.Sessions)},
		{"tasks", tasks},
		{"ready age", ready},
		{"attempts", fmt.Sprintf("%d running", rep.RunningAttempts)},
		{"schedules", schedules},
		{"alerts", rep.Alerts},
	} {
		fmt.Fprintf(out, "%-10s %s\n", row[0], row[1])
	}
}

func humanAge(seconds float64) string {
	return time.Duration(seconds * float64(time.Second)).Round(time.Second).String()
}
