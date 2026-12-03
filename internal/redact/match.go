// Package redact projects model requests without changing stored or effect bytes.
package redact

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	Reason     = "redaction_unavailable"
	MaxRequest = 8 << 20
	MaxDepth   = 32
	maxWork    = 256 << 20
	maxSpans   = 1 << 20
	secret     = "[REDACTED:secret]"
	credential = "[REDACTED:credential]"
)

var ErrUnavailable = errors.New(Reason)

// Cards keep their original, deliberately broader suppression policy.
var toolCardCredential = regexp.MustCompile(`(?im)-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:sk-(?:proj-)?[a-z0-9_-]{16,}|gh[pousr]_[a-z0-9]{16,}|github_pat_[a-z0-9_]{16,}|xox[baprs]-[a-z0-9-]{12,}|(?:AKIA|ASIA)[A-Z0-9]{16})\b|\bbearer[ 	]+\S+|\b(?:api[_-]?key|access[_-]?token|client[_-]?secret|password|secret|token)["']?[ 	]*[:=][ 	]*\S+|://[^/\s:@]+:[^/\s@]+@`)

func CardCredential(s string) bool { return toolCardCredential.MatchString(s) }

const quote = `(?:\\{7}|\\{3}|\\)?["']`

var shapes = []*regexp.Regexp{
	regexp.MustCompile(`(?is)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:sk-(?:proj-)?[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,}|xox[baprs]-[A-Za-z0-9-]{12,}|(?:AKIA|ASIA)[A-Z0-9]{16}|AIza[A-Za-z0-9_-]{35}|s[kr]_live_[A-Za-z0-9]{16,}|glpat-[A-Za-z0-9_-]{20,}|eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})\b`),
	regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@|https://(?:hooks\.slack\.com/services/|(?:canary\.|ptb\.)?discord(?:app)?\.com/api/webhooks/)[A-Za-z0-9_/-]{16,}`),
}

var assignments = regexp.MustCompile(`(?i)\b(?:bearer[ \t]+|(?:api[_-]?key|access[_-]?token|client[_-]?secret|password|secret|token)(?:` + quote + `)?[ \t]*[:=][ \t]*)(?:` + quote + `([^"'\\\r\n]{8,})` + quote + `|([A-Za-z0-9_+/=.-]{16,}))`)

// Matcher spends one request's shared work and span budgets. Do not reuse it
// across requests or goroutines; discard it after any refusal.
type Matcher struct {
	needles     []string
	work, spans int
}

func escaped(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// NewMatcher takes the authenticated values from one inventory snapshot.
func NewMatcher(values []string) *Matcher {
	m := &Matcher{work: maxWork, spans: maxSpans}
	seen := make(map[string]bool)
	for _, value := range values {
		if len(value) < 8 {
			continue
		}
		for depth := range 4 {
			if !seen[value] {
				seen[value] = true
				m.needles = append(m.needles, value)
			}
			if depth < 3 {
				next := escaped(value)
				if next == value {
					break
				}
				value = next
			}
		}
	}
	return m
}

type span struct {
	start, end int
	exact      bool
}

// ponytail: scan each needle separately; switch to a multi-pattern pass if
// real inventories exhaust the comparison budget on useful requests.
func (m *Matcher) exact(s string, hit func(span) bool) bool {
	for _, n := range m.needles {
		for i := 0; i+len(n) <= len(s); {
			end := len(s) - len(n) + 1
			bound := i + min(m.work, end-i)
			j := strings.IndexByte(s[i:bound], n[0])
			if j < 0 {
				m.work -= bound - i
				if bound < end {
					return false
				}
				break
			}
			m.work -= j + 1
			i += j
			k := 1
			for ; k < len(n); k++ {
				if m.work == 0 {
					return false
				}
				m.work--
				if s[i+k] != n[k] {
					break
				}
			}
			if k == len(n) && !hit(span{i, i + k, true}) {
				return false
			}
			i++
		}
	}
	return true
}

// Text masks content or checks a structural field, using the caller's
// remaining output budget (in decoded bytes, before JSON encoding).
func (m *Matcher) Text(s string, mask bool, limit int) (string, error) {
	out, ok := m.text(s, mask, limit)
	if !ok {
		return "", ErrUnavailable
	}
	return out, nil
}

func (m *Matcher) noExact(s string) bool {
	return m.exact(s, func(span) bool { return false })
}

func (m *Matcher) text(s string, mask bool, limit int) (string, bool) {
	if len(s) > MaxRequest || !utf8.ValidString(s) || limit < 0 {
		return "", false
	}
	limit = min(limit, MaxRequest)
	var spans []span
	hit := func(p span) bool {
		if !mask || m.spans == 0 {
			return false
		}
		m.spans--
		spans = append(spans, p)
		return true
	}
	if !m.exact(s, hit) || len(s) > m.work/(len(shapes)+1) {
		return "", false
	}
	m.work -= len(s) * (len(shapes) + 1)
	for _, re := range shapes {
		for _, p := range re.FindAllStringIndex(s, m.spans+1) {
			if !hit(span{p[0], p[1], false}) {
				return "", false
			}
		}
	}
	// Cap regex results even if the generic exclusions discard some candidates.
	matches := assignments.FindAllStringSubmatchIndex(s, m.spans+1)
	if len(matches) > m.spans {
		return "", false
	}
	for _, p := range matches {
		start, end := p[2], p[3]
		if start < 0 {
			start, end = p[4], p[5]
			v := s[start:end]
			if end < len(s) && s[end] == '(' || strings.HasPrefix(v, "process.env.") ||
				!strings.ContainsAny(v, "0123456789") || !strings.ContainsAny(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
				continue
			}
		}
		if v := s[start:end]; v == secret || v == credential {
			continue
		}
		if !hit(span{start, end, false}) {
			return "", false
		}
	}
	if len(spans) == 0 {
		return s, len(s) <= limit
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	merged := spans[:1]
	for _, p := range spans[1:] {
		last := &merged[len(merged)-1]
		if p.start < last.end {
			last.end = max(last.end, p.end)
			last.exact = last.exact || p.exact
		} else {
			merged = append(merged, p)
		}
	}
	marker := func(p span) string {
		if p.exact {
			return secret
		}
		return credential
	}
	size := len(s)
	for _, p := range merged {
		size += len(marker(p)) - (p.end - p.start)
	}
	if size > limit {
		return "", false
	}
	var out strings.Builder
	out.Grow(size)
	from := 0
	for _, p := range merged {
		out.WriteString(s[from:p.start])
		out.WriteString(marker(p))
		from = p.end
	}
	out.WriteString(s[from:])
	result := out.String()
	if !m.noExact(result) {
		return "", false
	}
	return result, true
}
