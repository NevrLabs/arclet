package sandbox

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestShellArguments(t *testing.T) {
	for _, tc := range []struct {
		args string
		want time.Duration
	}{
		{`{"command":"echo hi\nexit 3"}`, 120 * time.Second},
		{`{"command":"true","timeout_s":1}`, time.Second},
		{`{"command":"true","timeout_s":300}`, 300 * time.Second},
		{`{"command":"` + strings.Repeat("é", 2048) + `"}`, 120 * time.Second},
		{`{"command":"` + strings.Repeat("é", 2049) + `"}`, 0},
		{`{"command":"true","timeout_s":301}`, 0},
		{`{"command":"true","timeout_s":0}`, 0},
		{`{"command":"true","timeout_s":1.0}`, 0},
		{`{"command":"true","timeout_s":null}`, 0},
		{`{"command":"a","\u0063ommand":"b"}`, 0},
		{`{"command":"a","cwd":"/tmp"}`, 0},
		{`{"command":"a\u0000b"}`, 0},
		{`{"command":"\ud800"}`, 0},
		{`{"command":null}`, 0},
		{`{"Command":"true"}`, 0},
	} {
		if _, got := ShellArgs(json.RawMessage(tc.args)); got != tc.want {
			t.Errorf("args (first 36 bytes) %.36q: timeout = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestShellTailFitsEncodedReply(t *testing.T) {
	var capture shellCapture
	_, _ = capture.stdout.Write([]byte(strings.Repeat("é", 34000) + "stdout-tail"))
	_, _ = capture.stderr.Write([]byte(strings.Repeat(`\"<>`, 20000) + "stderr-tail"))
	result := capture.result(Result{Status: "exited", Exit: new(int)})
	if !result.Truncated || len(result.Stdout) > 64<<10 || len(result.Stderr) != 64<<10 {
		t.Fatal("raw tails did not respect the stream caps")
	}
	const limit = 1024
	result.Fit(limit)
	if result.ReplySize() > limit || !utf8.ValidString(result.Stdout) || !utf8.ValidString(result.Stderr) ||
		!strings.HasSuffix(result.Stdout, "stdout-tail") || !strings.HasSuffix(result.Stderr, "stderr-tail") {
		t.Fatal("encoded fit did not retain both tails within the reply budget")
	}
}
