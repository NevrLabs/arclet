// Package reviewtext renders untrusted text for plain-text approval reviews.
package reviewtext

import (
	"fmt"
	"strings"
	"unicode"
)

func UnsafeRune(r rune) bool {
	return r != ' ' && !unicode.IsGraphic(r) || unicode.Is(unicode.Co, r) || unicode.Is(unicode.Variation_Selector, r) || r == '\u034f'
}

func Escape(text string, limit int) (string, bool) {
	var out strings.Builder
	for _, r := range text {
		s := string(r)
		switch {
		case r == '\\':
			s = `\\`
		case UnsafeRune(r):
			if r <= 0xffff {
				s = fmt.Sprintf(`\u%04x`, r)
			} else {
				s = fmt.Sprintf(`\U%08x`, r)
			}
		}
		if out.Len()+len(s) > limit {
			return out.String(), false
		}
		out.WriteString(s)
	}
	return out.String(), true
}
