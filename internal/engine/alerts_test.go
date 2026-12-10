package engine

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"
)

func TestAlertDiagnosticLogLine(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "alert-diagnostic", fastLimits())
	destination, ok := lineageDestination(t, e, true)
	if !ok {
		t.Fatal("delivery_destination missing")
	}
	key := lineageOpKey(t, "operator", destination, "diagnostic")
	id := lineageInsertOperator(t, e, destination, key, 0, 0)
	fake := &lineageTransport{ack: "28:teams-ack-diagnostic"}
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	must(t, e.DispatchMessaging(ctx, fake))
	line := logs.String()
	want := fmt.Sprintf("teams_alert event=create receipt=%d destination=%d status_class=accepted", id, destination)
	if !strings.Contains(line, want) {
		t.Fatalf("diagnostic log = %q, want %q", line, want)
	}
	for _, forbidden := range []string{lineageConversation, "Authorization", "token", "secret", "https://"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("diagnostic log carries %q: %q", forbidden, line)
		}
	}
}

func TestAlertDiagnosticLogRefusedClass(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "alert-diagnostic-refused", fastLimits())
	destination, ok := lineageDestination(t, e, true)
	if !ok {
		t.Fatal("delivery_destination missing")
	}
	key := lineageOpKey(t, "operator", destination, "diagnostic-refused")
	id := lineageInsertOperator(t, e, destination, key, 0, 0)
	// NoCreate with zero RetryAfter is the refusal class.
	fake := &lineageTransport{noCreate: []time.Duration{0}}
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	must(t, e.DispatchMessaging(ctx, fake))
	line := logs.String()
	want := fmt.Sprintf("teams_alert event=create receipt=%d destination=%d status_class=refused", id, destination)
	if !strings.Contains(line, want) {
		t.Fatalf("diagnostic log = %q, want %q", line, want)
	}
}
func TestAlertAddRollsBackAnchorWhenDestinationInsertFails(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "alert-add-rollback", fastLimits())
	input := AlertDestinationInput{
		Name:           "rollback",
		BotID:          "28:rollback-bot",
		TenantID:       "11111111-2222-3333-4444-555555555555",
		ConversationID: "19:rollback-conversation@unq.gbl.spaces",
		ServiceURL:     "https://smba.trafficmanager.net/",
		PeerID:         "29:rollback-peer",
		SecretName:     "rollback-secret",
	}
	// Pre-insert a destination with the same name so the destination INSERT
	// fails inside the transaction, after the anchor session insert.
	if _, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.delivery_destination
		(name, channel, bot_id, tenant_id, conversation_id, service_url, peer_id, secret_name, session_id, enabled)
		VALUES ('rollback', 'teams', $1, $2, $3, $4, $5, $6, 'rollback-other', false)`,
		input.BotID, input.TenantID, input.ConversationID, input.ServiceURL, input.PeerID, input.SecretName); err != nil {
		t.Fatalf("seed duplicate destination: %v", err)
	}
	if _, err := e.AddAlertDestination(ctx, input); err == nil {
		t.Fatal("duplicate-name add must fail")
	}
	var sessions int
	must(t, e.Pool.QueryRow(ctx, `SELECT count(*)::int FROM arclet_core.session WHERE id='alert-rollback'`).Scan(&sessions))
	if sessions != 0 {
		t.Fatalf("failed add left the anchor session: sessions=%d, want 0", sessions)
	}
}
