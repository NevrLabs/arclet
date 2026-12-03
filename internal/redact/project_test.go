package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactProjectRequest(t *testing.T) {
	const value = "sample/foo"
	for _, tc := range []struct{ name, raw, want string }{
		{"message", `{"messages":[{"content":"keep sample/foo","role":"user"}]}`, `{"messages":[{"content":"keep [REDACTED:secret]","role":"user"}]}`},
		{"part", `{"messages":[{"content":[{"type":"text","text":"sample/foo"}]}]}`, `{"messages":[{"content":[{"text":"[REDACTED:secret]","type":"text"}]}]}`},
		{"call", `{"messages":[{"tool_calls":[{"function":{"arguments":"{\"x\":\"sample/foo\"}"},"id":"pair"}]}]}`, `{"messages":[{"tool_calls":[{"function":{"arguments":"{\"x\":\"[REDACTED:secret]\"}"},"id":"pair"}]}]}`},
		{"legacy-argument-alias", `{"Messages":[{"Tool_Calls":[{"Function":{"Arguments":"{\"x\":\"sample\\/foo\"}"}}]}]}`, `{"Messages":[{"Tool_Calls":[{"Function":{"Arguments":"{\"x\":\"[REDACTED:secret]\"}"}}]}]}`},
		{"unicode-argument-alias", `{"meſſageſ":[{"tool_callſ":[{"function":{"argumentſ":"[\"sample\\/foo\"]"}}]}]}`, `{"meſſageſ":[{"tool_callſ":[{"function":{"argumentſ":"[\"[REDACTED:secret]\"]"}}]}]}`},
		{"non-string-argument", `{"messages":[{"tool_calls":[{"function":{"arguments":null}}]}]}`, ""},
		{"title", `{"tools":[{"function":{"parameters":{"title":"sample/foo"}}}]}`, `{"tools":[{"function":{"parameters":{"title":"[REDACTED:secret]"}}}]}`},
		{"examples", `{"tools":[{"function":{"parameters":{"examples":[{"description":"sample/foo"}]}}}]}`, `{"tools":[{"function":{"parameters":{"examples":[{"description":"[REDACTED:secret]"}]}}}]}`},
		{"enum", `{"tools":[{"function":{"parameters":{"enum":["sample/foo"]}}}]}`, ""},
		{"role", `{"messages":[{"role":"sample/foo"}]}`, ""},
		{"image-url", `{"messages":[{"content":[{"type":"image_url","image_url":{"url":"sample/foo"}}]}]}`, ""},
		{"part-type", `{"messages":[{"content":[{"type":"sample/foo"}]}]}`, ""},
		{"call-id", `{"messages":[{"tool_calls":[{"id":"sample/foo"}]}]}`, ""},
		{"duplicate", `{"messages":[],"messag\u0065s":[]}`, ""},
		{"bad-surrogate", `{"messages":[{"content":"\ud800"}]}`, ""},
		{"valid-surrogate", `{"messages":[{"content":"\ud83c\udf08"}]}`, `{"messages":[{"content":"🌈"}]}`},
		{"replacement-rune", `{"messages":[{"content":"�"}]}`, `{"messages":[{"content":"�"}]}`},
		{"trailing", `{} false`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(tc.raw)
			got, err := NewMatcher([]string{value}).ProjectRequest(raw)
			if string(got) != tc.want || (err == ErrUnavailable) != (tc.want == "") || string(raw) != tc.raw {
				t.Fatalf("wrong projected copy or refusal (refused=%t)", err != nil)
			}
		})
	}
}

func TestRedactRequestEncodedCap(t *testing.T) {
	const start = `{"messages":[{"content":"`
	const end = `","role":"user"}]}`
	// The input can fit using literal <, but Go's canonical HTML escaping cannot.
	payload := json.RawMessage(start + strings.Repeat("<", MaxRequest/6) + end)
	if out, err := NewMatcher(nil).ProjectRequest(payload); out != nil || err != ErrUnavailable {
		t.Fatal("projected JSON grew past the encoded output cap")
	}
	payload = json.RawMessage(start + strings.Repeat("x", MaxRequest-len(start)-len(end)) + end)
	if out, err := NewMatcher(nil).ProjectRequest(payload); len(out) != MaxRequest || err != nil {
		t.Fatal("encoded output at the cap refused")
	}
}
