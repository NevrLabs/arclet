package redact

// Tests-only pass-through: before R1a there is no model redaction boundary.
// This adapter runs the same assertions against the baseline behavior.
const maxRequest = 8 << 20
const maxSpans = 1 << 20

type matcher struct{ work int }

func newMatcher(_ []string) *matcher { return &matcher{} }

func (*matcher) text(s string, _ bool, _ int) (string, bool) { return s, true }

func (*matcher) replayArguments(s string) (string, bool) { return s, true }
