package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/NevrLabs/arclet/internal/teams"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const alertsCreateConversationTimeout = 10 * time.Second

var (
	alertsTestTimeout      = 30 * time.Second
	alertsTestPollInterval = 100 * time.Millisecond
)

func teamsAlertsSwitch() (bool, error) {
	value, set := os.LookupEnv("ARCLET_TEAMS_ALERTS")
	if !set || value == "0" {
		return false, nil
	}
	if value == "1" {
		return true, nil
	}
	return false, errors.New("ARCLET_TEAMS_ALERTS must be 0 or 1")
}

func alertsUsage() error {
	return errors.New("usage: arclet alerts add NAME --tenant GUID --app-id ID --secret NAME (--user-aad-id ID | --conversation-id ID) [--service-url URL] | " +
		"alerts list | alerts enable NAME | alerts disable NAME | alerts remove NAME | alerts test NAME [--key K] | " +
		"alerts resend ID | alerts attach --schedule ID NAME | alerts detach --schedule ID")
}

type alertsDB struct {
	pool   *pgxpool.Pool
	engine *engine.Engine
}

func openAlerts(ctx context.Context) (*alertsDB, error) {
	pool, err := databasePool(ctx)
	if err != nil {
		return nil, err
	}
	if err := schemaCheck(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return &alertsDB{pool: pool, engine: &engine.Engine{Pool: pool}}, nil
}

func (db *alertsDB) close() {
	db.pool.Close()
}

func runAlerts(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return alertsUsage()
	}
	switch args[0] {
	case "add":
		return alertsAdd(ctx, args[1:], out)
	case "list":
		if len(args) != 1 {
			return alertsUsage()
		}
		return alertsList(ctx, out)
	case "enable", "disable", "remove":
		if len(args) != 2 || !validID(args[1]) {
			return alertsUsage()
		}
		return alertsSetEnabledOrRemove(ctx, args[0], args[1], out)
	case "test":
		return alertsTest(ctx, args[1:], out)
	case "resend":
		return alertsResend(ctx, args[1:], out)
	case "attach", "detach":
		return alertsAttach(ctx, args[0], args[1:], out)
	}
	return alertsUsage()
}

func alertOptions(args []string, allowed ...string) (map[string]string, []string, error) {
	known := map[string]bool{}
	for _, name := range allowed {
		known[name] = true
	}
	values := map[string]string{}
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		nameValue := strings.TrimPrefix(arg, "--")
		name, value, hasValue := strings.Cut(nameValue, "=")
		if !known[name] {
			return nil, nil, alertsUsage()
		}
		if !hasValue {
			i++
			if i == len(args) {
				return nil, nil, alertsUsage()
			}
			value = args[i]
		}
		if value == "" {
			return nil, nil, alertsUsage()
		}
		if _, duplicate := values[name]; duplicate {
			return nil, nil, alertsUsage()
		}
		values[name] = value
	}
	return values, positional, nil
}

func validAlertTeamsID(id string) bool {
	if len(id) == 0 || len(id) > 256 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(":@-_.", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func validAlertTenantID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
				continue
			}
			return false
		}
	}
	return true
}

func validAlertServiceURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "smba.trafficmanager.net") ||
		u.Port() != "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasSuffix(raw, "/") || !strings.HasSuffix(u.Path, "/") {
		return false
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func alertTokenURL(tenant string) string {
	return "https://login.microsoftonline.com/" + tenant + "/oauth2/v2.0/token"
}

func alertSecretResolver(pool *pgxpool.Pool, home string) teams.SecretResolver {
	return func(ctx context.Context, name, endpoint string) (string, error) {
		key, err := secrets.ReadKey(home)
		if err != nil {
			return "", err
		}
		defer clear(key)
		return secrets.Resolve(ctx, pool, key, name, endpoint, false)
	}
}

var alertsCreateConversation = func(ctx context.Context, pool *pgxpool.Pool, home string, destination teams.Destination, userAADID string) (string, error) {
	client := teams.NewClient(nil, alertSecretResolver(pool, home))
	return client.CreateConversation(ctx, destination, userAADID)
}

func alertsHome() (string, error) {
	path, err := socketPath(false)
	if err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

func alertsAdd(ctx context.Context, args []string, out io.Writer) error {
	values, positional, err := alertOptions(args, "tenant", "app-id", "secret", "user-aad-id", "conversation-id", "service-url")
	if err != nil || len(positional) != 1 || !validID(positional[0]) {
		return alertsUsage()
	}
	name := positional[0]
	tenant := values["tenant"]
	appID := values["app-id"]
	secretName := values["secret"]
	userAADID := values["user-aad-id"]
	conversationID := values["conversation-id"]
	if tenant == "" || appID == "" || secretName == "" || (userAADID == "") == (conversationID == "") {
		return alertsUsage()
	}
	if userAADID == "*" {
		return errors.New("alerts add: wildcard peer is not allowed")
	}
	if !validAlertTenantID(tenant) {
		return errors.New("alerts add: invalid tenant GUID")
	}
	if !validAlertTeamsID(appID) || !validID(secretName) || (userAADID != "" && !validAlertTeamsID(userAADID)) ||
		(conversationID != "" && (!validAlertTeamsID(conversationID) || conversationID == "." || conversationID == "..")) {
		return errors.New("alerts add: invalid identifier")
	}
	serviceURL := values["service-url"]
	if serviceURL == "" {
		serviceURL = "https://smba.trafficmanager.net/"
	}
	if !validAlertServiceURL(serviceURL) {
		return errors.New("alerts add: service_url must be an allowlisted https URL ending in / without . or .. segments")
	}
	db, err := openAlerts(ctx)
	if err != nil {
		return err
	}
	defer db.close()
	home, err := alertsHome()
	if err != nil {
		return err
	}
	resolve := alertSecretResolver(db.pool, home)
	if _, err := resolve(ctx, secretName, alertTokenURL(tenant)); err != nil {
		return errors.New("alerts add: cannot resolve secret")
	}
	peerID := userAADID
	if peerID == "" {
		peerID = conversationID
	}
	destination := teams.Destination{
		BotID:          appID,
		TenantID:       tenant,
		ConversationID: conversationID,
		ServiceURL:     serviceURL,
		PeerID:         peerID,
		SecretName:     secretName,
	}
	if userAADID != "" {
		call, cancel := context.WithTimeout(ctx, alertsCreateConversationTimeout)
		conversationID, err = alertsCreateConversation(call, db.pool, home, destination, userAADID)
		cancel()
		if err != nil || !validAlertTeamsID(conversationID) || conversationID == "." || conversationID == ".." {
			return errors.New("alerts add: create conversation refused or unconfirmed")
		}
		destination.ConversationID = conversationID
	}
	_, err = db.engine.AddAlertDestination(ctx, engine.AlertDestinationInput{
		Name:           name,
		BotID:          appID,
		TenantID:       tenant,
		ConversationID: conversationID,
		ServiceURL:     serviceURL,
		PeerID:         peerID,
		SecretName:     secretName,
	})
	if errors.Is(err, engine.ErrAlertAnchorExists) || errors.Is(err, engine.ErrAlertDestinationExists) {
		return errors.New("alerts add: destination or anchor session already exists")
	}
	if err != nil {
		return errors.New("alerts add: cannot add destination")
	}
	if _, err := fmt.Fprintf(out, "added alert destination %s (disabled)\n", name); err != nil {
		return err
	}
	if userAADID == "" {
		_, err = fmt.Fprintln(out, "alerts will go wherever this conversation id points; run `alerts test` to check it")
	}
	return err
}

func alertsSetEnabledOrRemove(ctx context.Context, command, name string, out io.Writer) error {
	db, err := openAlerts(ctx)
	if err != nil {
		return err
	}
	defer db.close()
	switch command {
	case "enable", "disable":
		enabled := command == "enable"
		err := db.engine.SetAlertDestinationEnabled(ctx, name, enabled)
		if errors.Is(err, engine.ErrNoAlertDestination) {
			return errors.New("alerts: destination not found")
		}
		if errors.Is(err, engine.ErrAlertDestinationEnableUse) {
			return errors.New("alerts enable: another destination is already enabled")
		}
		if err != nil {
			return errors.New("alerts: cannot update destination")
		}
		word := "disabled"
		if enabled {
			word = "enabled"
		}
		_, err = fmt.Fprintf(out, "alert destination %s %s\n", name, word)
		return err
	case "remove":
		err := db.engine.RemoveAlertDestination(ctx, name)
		if errors.Is(err, engine.ErrNoAlertDestination) {
			return errors.New("alerts remove: destination not found")
		}
		if errors.Is(err, engine.ErrAlertDestinationInUse) {
			return errors.New("alerts remove: destination has receipts or attached schedules; disable it")
		}
		if err != nil {
			return errors.New("alerts remove: cannot remove destination")
		}
		_, err = fmt.Fprintf(out, "removed alert destination %s\n", name)
		return err
	}
	return alertsUsage()
}

func alertsList(ctx context.Context, out io.Writer) error {
	db, err := openAlerts(ctx)
	if err != nil {
		return err
	}
	defer db.close()
	if _, err := fmt.Fprintln(out, "destinations:"); err != nil {
		return err
	}
	rows, err := db.pool.Query(ctx, `SELECT name, enabled FROM arclet_core.delivery_destination ORDER BY name COLLATE "C"`)
	if err != nil {
		return errors.New("alerts list: cannot list destinations")
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var enabled bool
		if rows.Scan(&name, &enabled) != nil {
			return errors.New("alerts list: cannot list destinations")
		}
		state := "disabled"
		if enabled {
			state = "enabled"
		}
		if _, err := fmt.Fprintf(out, "%s\t%s\n", name, state); err != nil {
			return err
		}
	}
	if rows.Err() != nil {
		return errors.New("alerts list: cannot list destinations")
	}
	if _, err := fmt.Fprintln(out, "receipts:"); err != nil {
		return err
	}
	receipts, err := db.pool.Query(ctx, `SELECT id, origin, state, coalesce(reason,''), extract(epoch FROM clock_timestamp()-created_at)
		FROM arclet_core.delivery_receipt WHERE origin<>'inbound' ORDER BY id DESC LIMIT 10`)
	if err != nil {
		return errors.New("alerts list: cannot list receipts")
	}
	defer receipts.Close()
	for receipts.Next() {
		var id int64
		var origin, state, reason string
		var age float64
		if receipts.Scan(&id, &origin, &state, &reason, &age) != nil {
			return errors.New("alerts list: cannot list receipts")
		}
		if reason == "" {
			reason = "-"
		}
		line := fmt.Sprintf("%d\t%s\t%s\t%s\t%s", id, origin, state, reason, humanAge(age))
		if state == "sent" {
			line += "\taccepted by Teams; not confirmed delivered (no read-back in S21a)"
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	if receipts.Err() != nil {
		return errors.New("alerts list: cannot list receipts")
	}
	return nil
}

func alertsTest(ctx context.Context, args []string, out io.Writer) error {
	values, positional, err := alertOptions(args, "key")
	if err != nil || len(positional) != 1 || !validID(positional[0]) {
		return alertsUsage()
	}
	name := positional[0]
	nonce := values["key"]
	if nonce == "" {
		nonce = newID()
	}
	if !validID(nonce) {
		return errors.New("alerts test: key must be 1-64 letters, digits, underscores or dashes")
	}
	db, err := openAlerts(ctx)
	if err != nil {
		return err
	}
	defer db.close()
	id, _, err := db.engine.QueueAlertTest(ctx, name, nonce)
	if errors.Is(err, engine.ErrNoAlertDestination) {
		return errors.New("alerts test: destination not found")
	}
	if err != nil {
		return errors.New("alerts test: cannot queue alert")
	}
	if _, err := fmt.Fprintf(out, "[arclet #%d operator] arclet alerts test: destination %s, nonce %s. Test message; no action needed.\n", id, name, nonce); err != nil {
		return err
	}
	deadline := time.Now().Add(alertsTestTimeout)
	for {
		var state string
		var reason *string
		err := db.pool.QueryRow(ctx, `SELECT state, reason FROM arclet_core.delivery_receipt WHERE id=$1`, id).Scan(&state, &reason)
		if err != nil {
			return errors.New("alerts test: cannot read receipt")
		}
		if state != "queued" {
			if reason != nil && *reason != "" {
				_, err = fmt.Fprintf(out, "state %s %s\n", state, *reason)
			} else {
				_, err = fmt.Fprintf(out, "state %s\n", state)
			}
			return err
		}
		if !time.Now().Before(deadline) {
			_, err = fmt.Fprintln(out, "state queued; no gateway with ARCLET_TEAMS_ALERTS=1 appears to be running")
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(alertsTestPollInterval):
		}
	}
}

func alertsResend(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 {
		return alertsUsage()
	}
	receiptID, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || receiptID <= 0 || strconv.FormatInt(receiptID, 10) != args[0] {
		return errors.New("alerts resend: invalid receipt ID")
	}
	db, err := openAlerts(ctx)
	if err != nil {
		return err
	}
	defer db.close()
	var reason *string
	_ = db.pool.QueryRow(ctx, `SELECT reason FROM arclet_core.delivery_receipt WHERE id=$1 AND origin<>'inbound'`, receiptID).Scan(&reason)
	if reason != nil && *reason == "payload_invalid" {
		_, _ = db.pool.Exec(ctx, `INSERT INTO arclet_core.delivery_receipt(origin, root_task_id, answer_entry_id, destination_id, op_key, deadline)
			SELECT 'operator', root_task_id, answer_entry_id, destination_id, jsonb_build_array('resend', id)::text,
				statement_timestamp() + interval '15 minutes'
			FROM arclet_core.delivery_receipt WHERE id=$1
			ON CONFLICT (op_key) DO NOTHING`, receiptID)
	}
	id, err := db.engine.ResendAlert(ctx, receiptID)
	if errors.Is(err, engine.ErrAlertPayloadInvalid) {
		return errors.New("alerts resend: payload_invalid receipts cannot be resent; the resend key was not consumed")
	}
	if errors.Is(err, engine.ErrNoAlertReceipt) || errors.Is(err, engine.ErrAlertResendInvalid) {
		return errors.New("alerts resend: only a failed destination receipt can be resent")
	}
	if errors.Is(err, engine.ErrAlertAlreadyResent) {
		return errors.New("alerts resend: receipt was already resent")
	}
	if err != nil {
		return errors.New("alerts resend: cannot resend receipt")
	}
	if reason != nil && *reason == "send_unconfirmed" {
		if _, err := fmt.Fprintln(out, "warning: after send_unconfirmed Teams may show a duplicate"); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "resent alert receipt %d as %d\n", receiptID, id)
	return err
}

func alertsAttach(ctx context.Context, command string, args []string, out io.Writer) error {
	values, positional, err := alertOptions(args, "schedule")
	if err != nil {
		return err
	}
	scheduleText := values["schedule"]
	scheduleID, parseErr := strconv.ParseInt(scheduleText, 10, 64)
	if parseErr != nil || scheduleID <= 0 || strconv.FormatInt(scheduleID, 10) != scheduleText {
		return alertsUsage()
	}
	db, err := openAlerts(ctx)
	if err != nil {
		return err
	}
	defer db.close()
	if command == "attach" {
		if len(positional) != 1 || !validID(positional[0]) {
			return alertsUsage()
		}
		if err := db.engine.AttachScheduleAlert(ctx, scheduleID, positional[0]); errors.Is(err, engine.ErrNoAlertDestination) {
			return errors.New("alerts attach: destination not found")
		} else if errors.Is(err, engine.ErrNoSchedule) {
			return errors.New("alerts attach: schedule not found")
		} else if err != nil {
			return errors.New("alerts attach: cannot attach schedule")
		}
		_, err = fmt.Fprintf(out, "schedule %d attached to alert destination %s; that schedule's answers may leave Arclet\n", scheduleID, positional[0])
		return err
	}
	if len(positional) != 0 {
		return alertsUsage()
	}
	if err := db.engine.DetachScheduleAlert(ctx, scheduleID); errors.Is(err, engine.ErrNoSchedule) {
		return errors.New("alerts detach: schedule not found")
	} else if err != nil {
		return errors.New("alerts detach: cannot detach schedule")
	}
	_, err = fmt.Fprintf(out, "schedule %d detached from alerts\n", scheduleID)
	return err
}

func validAlertDestinationConfig(destination engine.AlertDestination) bool {
	return validAlertTeamsID(destination.BotID) && validAlertTenantID(destination.TenantID) &&
		validAlertTeamsID(destination.ConversationID) && destination.ConversationID != "." && destination.ConversationID != ".." &&
		validAlertTeamsID(destination.PeerID) && destination.PeerID != "*" && validID(destination.SecretName) &&
		validAlertServiceURL(destination.ServiceURL)
}

func scanEnabledAlertDestination(row pgx.Row) (engine.AlertDestination, error) {
	var destination engine.AlertDestination
	err := row.Scan(&destination.ID, &destination.Name, &destination.BotID, &destination.TenantID,
		&destination.ConversationID, &destination.ServiceURL, &destination.PeerID, &destination.SecretName,
		&destination.SessionID, &destination.Enabled)
	return destination, err
}

var newTeamsAlertsTransport = func(ctx context.Context, e *engine.Engine, home string) (engine.MessagingTransport, error) {
	if e == nil || e.Pool == nil {
		return nil, errors.New("ARCLET_TEAMS_ALERTS requires a database")
	}
	resolve := alertSecretResolver(e.Pool, home)
	destination, err := scanEnabledAlertDestination(e.Pool.QueryRow(ctx, `SELECT id, name, bot_id, tenant_id, conversation_id, service_url, peer_id, secret_name, session_id, enabled
		FROM arclet_core.delivery_destination WHERE enabled LIMIT 1`))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("cannot inspect enabled Teams alert destination")
	}
	if err == nil {
		if !validAlertDestinationConfig(destination) {
			return nil, errors.New("ARCLET_TEAMS_ALERTS enabled destination is invalid")
		}
		if _, err := resolve(ctx, destination.SecretName, alertTokenURL(destination.TenantID)); err != nil {
			return nil, errors.New("ARCLET_TEAMS_ALERTS enabled destination secret cannot be resolved")
		}
	}
	lookup := func(ctx context.Context, botID, conversationID string) (teams.Destination, error) {
		row, err := engine.LookupAlertDestination(ctx, e.Pool, botID, conversationID)
		if err != nil {
			return teams.Destination{}, err
		}
		return teams.Destination{
			BotID:          row.BotID,
			TenantID:       row.TenantID,
			ConversationID: row.ConversationID,
			ServiceURL:     row.ServiceURL,
			PeerID:         row.PeerID,
			SecretName:     row.SecretName,
			Enabled:        row.Enabled,
		}, nil
	}
	return teams.NewClient(lookup, resolve), nil
}
