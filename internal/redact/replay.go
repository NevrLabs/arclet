package redact

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/strictjson"
)

// ReplayArguments produces an outgoing copy. Keys and scalars are checked,
// not rewritten, and json.Number preserves the original numeric precision.
func (m *Matcher) ReplayArguments(raw string) (string, error) {
	out, ok := m.replayArguments(raw)
	if !ok {
		return "", ErrUnavailable
	}
	return out, nil
}

func (m *Matcher) replayArguments(raw string) (string, bool) {
	if !strictjson.ValidToolArguments(raw) {
		return "", false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	left := strictjson.MaxToolArguments
	charge := func(n int) bool {
		left -= n
		return left >= 0
	}
	var read func(int) (any, bool)
	read = func(depth int) (any, bool) {
		tok, err := d.Token()
		if err != nil {
			return nil, false
		}
		switch v := tok.(type) {
		case string:
			out, ok := m.text(v, true, left)
			return out, ok && charge(jsonStringSize(out))
		case json.Delim:
			if depth == MaxDepth || !charge(2) {
				return nil, false
			}
			if v == '{' {
				obj := make(map[string]any)
				for d.More() {
					k, err := d.Token()
					key, ok := k.(string)
					if err != nil || !ok {
						return nil, false
					}
					if _, exists := obj[key]; exists || !charge(jsonStringSize(key)+1) || len(obj) != 0 && !charge(1) {
						return nil, false
					}
					if _, ok := m.text(key, false, len(key)); !ok {
						return nil, false
					}
					if obj[key], ok = read(depth + 1); !ok {
						return nil, false
					}
				}
				_, err := d.Token()
				return obj, err == nil
			}
			arr := make([]any, 0)
			for d.More() {
				if len(arr) != 0 && !charge(1) {
					return nil, false
				}
				item, ok := read(depth + 1)
				if !ok {
					return nil, false
				}
				arr = append(arr, item)
			}
			_, err = d.Token()
			return arr, err == nil
		default:
			b, err := json.Marshal(tok)
			if err != nil || !charge(len(b)) {
				return nil, false
			}
			_, ok := m.text(string(b), false, len(b))
			return tok, ok
		}
	}
	value, ok := read(0)
	if !ok {
		return "", false
	}
	b, err := json.Marshal(value)
	out := string(b)
	if err != nil || !strictjson.ValidToolArguments(out) || !m.noExact(out) {
		return "", false
	}
	return out, true
}

// The marshal uses Go's default HTML-escaping policy. Count before allocating.
func jsonStringSize(s string) int {
	n := 2
	for _, r := range s {
		switch r {
		case '\\', '"', '\b', '\f', '\n', '\r', '\t':
			n += 2
		case '<', '>', '&', '\u2028', '\u2029':
			n += 6
		default:
			if r < 0x20 {
				n += 6
			} else {
				n += utf8.RuneLen(r)
			}
		}
	}
	return n
}
