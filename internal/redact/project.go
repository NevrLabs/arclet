package redact

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/strictjson"
)

// ProjectRequest projects one encoded chat request without changing its input.
func (m *Matcher) ProjectRequest(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > MaxRequest || !utf8.Valid(raw) {
		return nil, ErrUnavailable
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, ok := requestValue(d, raw, 0)
	if _, object := v.(map[string]any); !ok || !object || d.Decode(new(any)) != io.EOF {
		return nil, ErrUnavailable
	}
	p := requestProjection{matcher: m}
	if !p.write(v, requestField) {
		return nil, ErrUnavailable
	}
	return p.out, nil
}

// Check container depth and duplicate decoded keys as we read, not after an
// unconstrained unmarshal. Input length is bounded before entering the decoder.
func requestValue(d *json.Decoder, raw []byte, depth int) (any, bool) {
	start := d.InputOffset()
	tok, err := d.Token()
	if err != nil {
		return nil, false
	}
	delim, nested := tok.(json.Delim)
	if !nested {
		s, isString := tok.(string)
		return tok, !isString || requestString(raw[start:d.InputOffset()], s)
	}
	if depth == MaxDepth {
		return nil, false
	}
	switch delim {
	case '{':
		obj := make(map[string]any)
		for d.More() {
			start := d.InputOffset()
			k, err := d.Token()
			key, ok := k.(string)
			if err != nil || !ok || !requestString(raw[start:d.InputOffset()], key) {
				return nil, false
			}
			if _, duplicate := obj[key]; duplicate {
				return nil, false
			}
			if obj[key], ok = requestValue(d, raw, depth+1); !ok {
				return nil, false
			}
		}
		end, err := d.Token()
		return obj, err == nil && end == json.Delim('}')
	case '[':
		arr := make([]any, 0)
		for d.More() {
			item, ok := requestValue(d, raw, depth+1)
			if !ok {
				return nil, false
			}
			arr = append(arr, item)
		}
		end, err := d.Token()
		return arr, err == nil && end == json.Delim(']')
	default:
		return nil, false
	}
}

type field uint8

const (
	structure field = iota
	requestField
	messagesField
	messageField
	contentField
	partField
	callsField
	callField
	functionField
	argumentsField
	toolsField
	textField
)

func objectField(parent field, obj map[string]any, key string) field {
	// Struct fields in the adapter use encoding/json's Unicode case folding.
	// Classify those aliases too, so a legacy spelling cannot bypass replay.
	switch parent {
	case requestField:
		switch {
		case strings.EqualFold(key, "messages"):
			return messagesField
		case strings.EqualFold(key, "tools"):
			return toolsField
		}
	case messageField:
		switch {
		case strings.EqualFold(key, "content"):
			return contentField
		case strings.EqualFold(key, "tool_calls"):
			return callsField
		}
	case partField:
		// The engine already renders text_file as a wire text part.
		if key == "text" && obj["type"] == "text" {
			return textField
		}
	case callField:
		if strings.EqualFold(key, "function") {
			return functionField
		}
	case functionField:
		if strings.EqualFold(key, "arguments") {
			return argumentsField
		}
	case toolsField:
		switch key {
		case "description", "title":
			if _, ok := obj[key].(string); ok {
				return textField
			}
		case "const", "enum", "required", "default", "examples":
			return structure // literal values, not declaration prose
		}
		return toolsField
	}
	return structure
}

func itemField(parent field) field {
	switch parent {
	case messagesField:
		return messageField
	case contentField:
		return partField
	case callsField:
		return callField
	case toolsField:
		return toolsField
	default:
		return structure
	}
}

type requestProjection struct {
	matcher *Matcher
	out     []byte
}

func (p *requestProjection) room(n int) bool {
	need := len(p.out) + n
	if need > MaxRequest {
		return false
	}
	if need > cap(p.out) {
		b := make([]byte, len(p.out), min(MaxRequest, max(need, cap(p.out)*2)))
		copy(b, p.out)
		p.out = b
	}
	return true
}

func (p *requestProjection) add(s string) bool {
	if !p.room(len(s)) {
		return false
	}
	p.out = append(p.out, s...)
	return true
}

func (p *requestProjection) quoted(s string, f field) bool {
	var err error
	if f == argumentsField {
		s, err = p.matcher.ReplayArguments(s)
	} else {
		s, err = p.matcher.Text(s, f == textField || f == contentField, MaxRequest-len(p.out))
	}
	if err != nil || !p.room(jsonStringSize(s)) {
		return false
	}
	b, _ := json.Marshal(s)
	p.out = append(p.out, b...)
	return true
}

func (p *requestProjection) write(v any, f field) bool {
	if f == argumentsField {
		s, ok := v.(string)
		return ok && p.quoted(s, f)
	}
	switch x := v.(type) {
	case map[string]any:
		if !p.add("{") {
			return false
		}
		for i, key := range slices.Sorted(maps.Keys(x)) {
			if i != 0 && !p.add(",") || !p.quoted(key, structure) || !p.add(":") || !p.write(x[key], objectField(f, x, key)) {
				return false
			}
		}
		return p.add("}")
	case []any:
		if !p.add("[") {
			return false
		}
		for i, item := range x {
			if i != 0 && !p.add(",") || !p.write(item, itemField(f)) {
				return false
			}
		}
		return p.add("]")
	case string:
		return p.quoted(x, f)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return false
		}
		_, err = p.matcher.Text(string(b), false, len(b))
		return err == nil && p.add(string(b))
	}
}

// Strictly validate the encoded string at the decoder boundary: encoding/json
// otherwise replaces unpaired surrogate escapes with U+FFFD.
func requestString(raw []byte, value string) bool {
	if !strings.ContainsRune(value, utf8.RuneError) {
		return true
	}
	return strictjson.ValidSurrogates(bytes.TrimLeft(raw, " \r\n\t,:"))
}
