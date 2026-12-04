package engine

import (
	"encoding/json"
	"strings"
	"testing"
)

// ValidPlan is the gate for already-decoded plan data on both routes.
func TestValidPlan(t *testing.T) {
	entry := func(content, status, priority string) PlanEntry {
		return PlanEntry{Content: content, Status: status, Priority: priority}
	}
	many := make([]PlanEntry, PlanEntriesMax+1)
	for i := range many {
		many[i] = entry("step", "pending", "medium")
	}
	edge := make([]PlanEntry, PlanEntriesMax)
	for i := range edge {
		edge[i] = entry("step", "in_progress", "low")
	}
	for _, tc := range []struct {
		name    string
		entries []PlanEntry
		ok      bool
	}{
		{"valid", []PlanEntry{entry("Read", "completed", "high")}, true},
		{"editable ceiling", edge, true},
		{"empty list", []PlanEntry{}, false},
		{"too many", many, false},
		{"unknown status", []PlanEntry{entry("Read", "done", "high")}, false},
		{"unknown priority", []PlanEntry{entry("Read", "pending", "urgent")}, false},
		{"empty content", []PlanEntry{entry("", "pending", "medium")}, false},
		{"oversize content", []PlanEntry{entry(strings.Repeat("a", PlanContentBytes+1), "pending", "medium")}, false},
		// 167 three-byte runes are 501 bytes even though the schema's
		// character ceiling allows them.
		{"multibyte oversize", []PlanEntry{entry(strings.Repeat("€", 167), "pending", "medium")}, false},
		{"multibyte at bound", []PlanEntry{entry(strings.Repeat("€", 166), "pending", "medium")}, true},
		{"nul content", []PlanEntry{entry("a\x00b", "pending", "medium")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidPlan(tc.entries); got != tc.ok {
				t.Fatalf("ValidPlan(%v) = %t, want %t", tc.entries, got, tc.ok)
			}
		})
	}
}

// PlanEntries refuses the same shapes from raw JSON, including trailing data.
func TestPlanEntriesStrict(t *testing.T) {
	valid := `{"entries":[{"content":"Read","status":"completed","priority":"high"}]}`
	if _, ok := PlanEntries(json.RawMessage(valid)); !ok {
		t.Fatal("valid plan refused")
	}
	for _, raw := range []string{
		valid + `{}`, // trailing JSON
		`{"entries":[]}`,
		`{"entries":[{"content":"Read","status":"done"}]}`,
		`{"entries":[{"content":"Read","status":"pending","priority":"urgent"}]}`,
		`{"entries":[{"content":"Read","status":"pending"}],"extra":1}`,
		`{"entries":[{"content":"Read","status":"pending","owner":"me"}]}`,
	} {
		if _, ok := PlanEntries(json.RawMessage(raw)); ok {
			t.Fatalf("PlanEntries accepted %s", raw)
		}
	}
}
