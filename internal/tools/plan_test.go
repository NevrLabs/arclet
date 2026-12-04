package tools

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func planArgs(entries ...string) string {
	return `{"entries":[` + strings.Join(entries, ",") + `]}`
}

func TestUpdatePlanRefusesInvalidEntries(t *testing.T) {
	entry := func(content, status, priority string) string {
		s := fmt.Sprintf(`{"content":%q,"status":%q`, content, status)
		if priority != "" {
			s += fmt.Sprintf(`,"priority":%q`, priority)
		}
		return s + "}"
	}
	many := make([]string, engine.PlanEntriesMax+1)
	for i := range many {
		many[i] = entry("step", "pending", "")
	}
	for _, tc := range []struct {
		name string
		args string
	}{
		{"empty list", planArgs()},
		{"too many entries", planArgs(many...)},
		{"unknown status", planArgs(entry("step", "done", ""))},
		{"unknown priority", planArgs(entry("step", "pending", "urgent"))},
		{"unknown root field", `{"entries":[` + entry("step", "pending", "") + `],"extra":true}`},
		{"unknown entry field", `{"entries":[{"content":"step","status":"pending","owner":"me"}]}`},
		{"empty content", planArgs(entry("", "pending", ""))},
		{"oversize content", planArgs(entry(strings.Repeat("a", engine.PlanContentBytes+1), "pending", ""))},
		{"missing status", `{"entries":[{"content":"step"}]}`},
		{"duplicate key", `{"entries":[{"content":"step","content":"other","status":"pending"}]}`},
		{"entries not a list", `{"entries":{"content":"step"}}`},
		{"null entries", `{"entries":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := UpdatePlan()
			if _, ok := engine.PlanEntries(json.RawMessage(tc.args)); ok {
				t.Fatalf("PlanEntries accepted %s", tc.args)
			}
			if tool.ValidateArgs(json.RawMessage(tc.args)) {
				t.Fatalf("ValidateArgs accepted %s", tc.args)
			}
			if res, err := tool.Run(t.Context(), json.RawMessage(tc.args), "k"); err == nil {
				t.Fatalf("Run accepted %s and returned %v", tc.args, res)
			}
		})
	}
}

func TestUpdatePlanDecodesEntries(t *testing.T) {
	args := planArgs(`{"content":"Read the brief","status":"completed"}`,
		`{"content":"Implement the projection","status":"in_progress","priority":"high"}`)
	want := []engine.PlanEntry{
		{Content: "Read the brief", Status: "completed", Priority: "medium"},
		{Content: "Implement the projection", Status: "in_progress", Priority: "high"},
	}
	got, ok := engine.PlanEntries(json.RawMessage(args))
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("PlanEntries = %v (%t); want %v", got, ok, want)
	}
	tool := UpdatePlan()
	if !tool.ValidateArgs(json.RawMessage(args)) {
		t.Fatal("ValidateArgs refused valid entries")
	}
	res, err := tool.Run(t.Context(), json.RawMessage(args), "k")
	body, marshalErr := json.Marshal(res)
	if err != nil || marshalErr != nil || string(body) != `{"ok":true}` {
		t.Fatalf("Run = %s, %v; want the ok envelope", body, err)
	}
}
