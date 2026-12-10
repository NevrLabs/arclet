package engine

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"testing"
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
