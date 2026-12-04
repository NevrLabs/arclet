package tools

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/NevrLabs/arclet/internal/engine"
)

// UpdatePlanName is the model-visible plan tool.
const UpdatePlanName = engine.PlanToolName

const updatePlanSchema = `{"type":"object","required":["entries"],"additionalProperties":false,` +
	`"properties":{"entries":{"type":"array","minItems":1,"maxItems":50,` +
	`"items":{"type":"object","required":["content","status"],"additionalProperties":false,"properties":{` +
	`"content":{"type":"string","minLength":1,"maxLength":500,"description":"One task, ideally one line"},` +
	`"status":{"type":"string","enum":["pending","in_progress","completed"]},` +
	`"priority":{"type":"string","enum":["high","medium","low"],"default":"medium"}}}}}}`

// UpdatePlan publishes the agent's task list. It has no effect outside the
// session: the accepted arguments are the plan the ACP bridge projects.
func UpdatePlan() engine.Tool {
	return engine.Tool{
		Version:     1,
		Replay:      "safe", // re-running only re-stores the same plan
		Description: "Replace the session plan with the full task list; send every entry on each call. The whole argument JSON must stay under 16 KiB, and content is limited to 500 bytes, not characters.",
		Schema:      json.RawMessage(updatePlanSchema),
		Scope:       "arclet:update_plan/v1",
		TurnOnly:    true,
		ValidateArgs: func(raw json.RawMessage) bool {
			_, ok := engine.PlanEntries(raw)
			return ok
		},
		Run: func(_ context.Context, args json.RawMessage, _ string) (any, error) {
			if _, ok := engine.PlanEntries(args); !ok {
				return nil, errors.New("invalid arguments")
			}
			return struct {
				OK bool `json:"ok"`
			}{true}, nil
		},
	}
}
