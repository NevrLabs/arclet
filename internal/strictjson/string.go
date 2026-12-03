// Package strictjson validates JSON without losing the spelling of its values.
package strictjson

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"
)

// Equal matches the full typed shape (including zero-valued and null fields)
// after JSONB key reordering. Hashes still use the typed struct, not a map.
func Equal(a, b []byte) bool {
	decode := func(raw []byte) any {
		var v any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if d.Decode(&v) != nil || d.Decode(new(any)) != io.EOF {
			return nil
		}
		return v
	}
	x := decode(a)
	return x != nil && reflect.DeepEqual(x, decode(b))
}

// Fields reads an exact-key object before any case-insensitive struct or
// union decode. Keep raw members for nested validation and JSON string checks.
func Fields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if !utf8.Valid(raw) {
		return nil, false
	}
	if prefix, err := dec.Token(); err != nil || prefix != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, false
		}
		name := key.(string)
		if _, exists := fields[name]; exists {
			return nil, false
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return nil, false
		}
		fields[name] = value
	}
	end, err := dec.Token()
	return fields, err == nil && end == json.Delim('}') && dec.Decode(new(any)) == io.EOF
}

// String also rejects unpaired escaped surrogates (encoding/json would
// silently substitute U+FFFD). A literal, valid U+FFFD is allowed.
func String(raw json.RawMessage, out *string) bool {
	if len(raw) == 0 || raw[0] != '"' || !utf8.Valid(raw) || json.Unmarshal(raw, out) != nil || strings.ContainsRune(*out, 0) {
		return false
	}
	if !strings.ContainsRune(*out, utf8.RuneError) {
		return true
	}
	return ValidSurrogates(raw)
}

// ValidSurrogates checks surrogate pairing in a syntactically valid JSON string.
func ValidSurrogates(raw []byte) bool {
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		var code uint16
		for _, c := range raw[i+1 : i+5] {
			if c >= 'a' {
				c -= 'a' - 10
			} else if c >= 'A' {
				c -= 'A' - 10
			} else {
				c -= '0'
			}
			code = code<<4 | uint16(c)
		}
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code >= 0xd800 && code <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' || raw[i+3]|32 != 'd' || (raw[i+4]|32) < 'c' || (raw[i+4]|32) > 'f' {
				return false
			}
			i += 6
		}
	}
	return true
}
