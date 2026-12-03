package strictjson

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

const MaxToolArguments = 16 << 10

// ValidToolArguments checks the adapter's limit and JSONB-compatible syntax.
// JSON syntax alone permits NUL and unpaired UTF-16 surrogates.
func ValidToolArguments(args string) bool {
	if len(args) > MaxToolArguments || !utf8.ValidString(args) || !json.Valid([]byte(args)) {
		return false
	}
	for {
		i := strings.IndexByte(args, '\\')
		if i < 0 {
			return true
		}
		if args[i+1] != 'u' {
			args = args[i+2:]
			continue
		}
		// json.Valid guarantees a complete escape with four hex digits.
		n, _ := strconv.ParseUint(args[i+2:i+6], 16, 16)
		args = args[i+6:]
		switch {
		case n == 0 || n >= 0xDC00 && n <= 0xDFFF:
			return false
		case n >= 0xD800 && n <= 0xDBFF:
			if !strings.HasPrefix(args, `\u`) {
				return false
			}
			low, _ := strconv.ParseUint(args[2:6], 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return false
			}
			args = args[6:]
		}
	}
}
