package redact

import (
	"encoding/json"
	"strings"
)

const PlaceholderReply = `{"error":"redaction_placeholder"}`

// HasPlaceholder checks decoded string tokens, including object keys. Do not
// decode into a map: duplicate keys in a pending call can hide an earlier hit.
func HasPlaceholder(args string) bool {
	if !json.Valid([]byte(args)) {
		return false
	}
	d := json.NewDecoder(strings.NewReader(args))
	d.UseNumber()
	for {
		token, err := d.Token()
		if err != nil {
			return false
		}
		if s, ok := token.(string); ok && (strings.Contains(s, secret) || strings.Contains(s, credential)) {
			return true
		}
	}
}
