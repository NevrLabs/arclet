package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactSpans(t *testing.T) {
	shaped := "ghp_" + strings.Repeat("Ab1", 12)
	for i, tc := range []struct {
		values []string
		input  string
		want   string
	}{
		{[]string{"ABCDEFGH", "EFGHIJKLM"}, "before ABCDEFGHIJKLM after", "before [REDACTED:secret] after"},
		{[]string{"AAAAAAAA"}, "AAAAAAAAAAA", "[REDACTED:secret]"},
		{[]string{"REDACTED"}, "REDACTED", ""},
		{[]string{"head ghp_Ab1"}, "head " + shaped, "[REDACTED:secret]"},
		{nil, `{"password":"[REDACTED:secret]"}`, `{"password":"[REDACTED:secret]"}`},
		{[]string{"REDACTED"}, "ghp_0123456789abcdefghij0123456789abcdef", ""},
		{nil, "-----BEGIN PRIVATE KEY-----\nbody\n-----END PRIVATE KEY-----\nclean", "[REDACTED:credential]\nclean"},
		{nil, "-----BEGIN OPENSSH PRIVATE KEY-----\nbody", "[REDACTED:credential]"},
		{nil, `token = process.env.API_TOKEN; token = load(x); "password": null`, `token = process.env.API_TOKEN; token = load(x); "password": null`},
		{nil, `token = os.getenv("MY_TOKEN"); revision deadbeef12345678`, `token = os.getenv("MY_TOKEN"); revision deadbeef12345678`},
	} {
		m := newMatcher(tc.values)
		got, ok := m.text(tc.input, true, maxRequest)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("case %d: span union, shape or output check failed (ok=%t)", i, ok)
		}
	}
}

func TestRedactEscapes(t *testing.T) {
	value := `quoted"<fixture`
	assignment := `{"password":"synthetic42Value"}`
	for depth := range 4 {
		m := newMatcher([]string{`quoted"<fixture`})
		got, ok := m.text(value+" "+assignment, true, maxRequest)
		if !ok || !strings.HasPrefix(got, "[REDACTED:secret] ") || !strings.Contains(got, "[REDACTED:credential]") || strings.Contains(got, "synthetic42Value") {
			t.Fatalf("failed at escape depth %d", depth)
		}
		v, _ := json.Marshal(value)
		a, _ := json.Marshal(assignment)
		value, assignment = string(v[1:len(v)-1]), string(a[1:len(a)-1])
	}
}

func TestRedactBounds(t *testing.T) {
	m := newMatcher([]string{"AAAAAAAA"})
	if _, ok := m.text(strings.Repeat("A", maxSpans+8), true, maxRequest); ok {
		t.Fatal("span flood accepted")
	}
	m = newMatcher([]string{"AAAAAAAA"})
	if _, ok := m.text("AAAAAAAA", true, 8); ok {
		t.Error("expanded output exceeded available space")
	}
	m = newMatcher([]string{"AAAAAAAA"})
	m.work = 20
	for range 2 {
		if _, ok := m.text("xx", true, maxRequest); !ok {
			t.Fatal("in-budget scan refused")
		}
	}
	if _, ok := m.text("xx", true, maxRequest); ok {
		t.Error("cumulative regex work not bounded")
	}
	m = newMatcher([]string{"AAAAAAAA"})
	m.work = 40
	if _, ok := m.text("AAAAAAAA", true, maxRequest); ok {
		t.Error("output verification not charged")
	}
	if _, ok := newMatcher(nil).text(strings.Repeat("x", maxRequest+1), true, maxRequest); ok {
		t.Error("oversize input accepted")
	}
}

func TestRedactReplay(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"escaped-slash", `{"path":"sample\/foo","keep":true}`, `{"keep":true,"path":"[REDACTED:secret]"}`},
		{"unicode-escape", `["sample\u002ffoo",9007199254740993]`, `["[REDACTED:secret]",9007199254740993]`},
		{"key", `{"k":{"sample\/foo":"keep"}}`, ""},
		{"number", `{"n":12345678}`, ""},
		{"invalid", `{"missing":}`, ""},
		{"unpaired", `["\ud800"]`, ""},
		{"nul", `["\u0000"]`, ""},
		{"literal-escape", `["\\u0000"]`, `["\\u0000"]`},
		{"duplicate", `{"x":1,"\u0078":2}`, ""},
		{"depth", strings.Repeat("[", 33) + `0` + strings.Repeat("]", 33), ""},
		{"growth", `{"text":"` + strings.Repeat("sample/foo", 1000) + `"}`, ""},
		{"at-limit", `"` + strings.Repeat("x", 16382) + `"`, `"` + strings.Repeat("x", 16382) + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := newMatcher([]string{"sample/foo", "12345678"}).replayArguments(tc.input)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("wrong replay projection (accepted=%t)", ok)
			}
		})
	}
}
