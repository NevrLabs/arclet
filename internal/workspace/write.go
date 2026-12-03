// Package workspace owns the pure workspace-write argument and review formats.
package workspace

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/reviewtext"
	"github.com/NevrLabs/arclet/internal/strictjson"
)

const (
	WriteFormat = "workspace-write/v1"
	WriteLimit  = 1 << 20
	// A complete review can describe at most this much extra pre-image text.
	WriteReviewPreLimit = WriteLimit + writeDiffLimit
	writeDiffLimit      = 8 << 10
	StagePrefix         = ".arclet-stage-"
	diffTruncated       = "… [diff truncated]"
	WriteSizeCode       = "workspace_input_too_large"
)

func IsWrite(name string) bool { return name == "write_file" || name == "edit_file" }

type WriteArgs struct {
	Path                      string
	content, old, replacement string
}

func DecodeWriteArgs(name, raw string) (a WriteArgs, code string) {
	if len(raw) > WriteLimit {
		return a, WriteSizeCode
	}
	fields, ok := strictjson.Fields(json.RawMessage(raw))
	if !ok || !strictjson.String(fields["path"], &a.Path) {
		return a, "workspace_invalid_args"
	}
	if name == "write_file" {
		ok = len(fields) == 2 && strictjson.String(fields["content"], &a.content)
	} else {
		ok = len(fields) == 3 && strictjson.String(fields["old_string"], &a.old) && a.old != "" && strictjson.String(fields["new_string"], &a.replacement)
	}
	if !ok {
		return a, "workspace_invalid_args"
	}
	a.Path, ok = Path(a.Path)
	if !ok {
		return a, "workspace_path_refused"
	}
	return a, ""
}

func Path(s string) (string, bool) {
	if len(s) == 0 || len(s) > 256 || !filepath.IsLocal(s) || !utf8.ValidString(s) || strings.ContainsAny(s, `\:`) ||
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) }) >= 0 {
		return "", false
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." || strings.EqualFold(part, ".git") || strings.HasPrefix(strings.ToLower(part), StagePrefix) || (part != "." && strings.TrimRight(part, ". ") != part) {
			return "", false
		}
	}
	p := path.Clean(s)
	return p, p != "." && !strings.HasSuffix(s, "/") && !strings.HasSuffix(s, "/.")
}

type WriteImage struct {
	SHA256 string `json:"sha256"`
	Length int64  `json:"length"`
	Mode   uint32 `json:"mode"`
	UID    uint32 `json:"uid"`
	GID    uint32 `json:"gid"`
}

type WritePre struct{ *WriteImage }

func (p WritePre) MarshalJSON() ([]byte, error) {
	if p.WriteImage == nil {
		return []byte(`"absent"`), nil
	}
	return json.Marshal(p.WriteImage)
}

func (p *WritePre) UnmarshalJSON(raw []byte) error {
	if string(raw) == `"absent"` {
		p.WriteImage = nil
		return nil
	}
	return json.Unmarshal(raw, &p.WriteImage)
}

type writeArg struct {
	SHA256 string `json:"sha256"`
	Length int    `json:"length"`
}

type writeFingerprints struct {
	Content *writeArg `json:"content,omitempty"`
	Old     *writeArg `json:"old_string,omitempty"`
	New     *writeArg `json:"new_string,omitempty"`
	Matches int       `json:"expected_matches,omitempty"`
}

func (a WriteArgs) Fingerprints(name string) writeFingerprints {
	fingerprint := func(s string) *writeArg { return &writeArg{digest(s), len(s)} }
	if name == "write_file" {
		return writeFingerprints{Content: fingerprint(a.content)}
	}
	return writeFingerprints{Old: fingerprint(a.old), New: fingerprint(a.replacement), Matches: 1}
}

type WritePlan struct {
	Format       string            `json:"format"`
	Tool         string            `json:"tool"`
	Version      int               `json:"version"`
	Authority    string            `json:"authority"`
	Scope        string            `json:"scope"`
	Path         string            `json:"path"`
	Parent       [2]uint64         `json:"parent_dev_ino"`
	Pre          WritePre          `json:"pre"`
	Post         WriteImage        `json:"post"`
	Args         writeFingerprints `json:"args"`
	ReviewSHA256 string            `json:"review_sha256"`
}

func (p WritePlan) Bind() string {
	return digest("arclet:" + WriteFormat + "\x00" + string(mustJSON(p)))
}

// WriteReview is the public, bounded projection, never the execution plan.
type WriteReview struct {
	Tool        string `json:"tool"`
	Action      string `json:"action"`
	Target      string `json:"target"`
	PriorBytes  *int64 `json:"prior_bytes"`
	ResultBytes int64  `json:"result_bytes"`
	Matches     int    `json:"edit_count"`
	Mode        uint32 `json:"mode"`
	Diff        string `json:"diff"`
	Complete    bool   `json:"review_complete"`
}

func (r WriteReview) Valid() bool {
	if !IsWrite(r.Tool) || r.Target == "" || len(r.Target) > 6*256 || r.Diff == "" || len(r.Diff) > writeDiffLimit ||
		!utf8.ValidString(r.Target) || !utf8.ValidString(r.Diff) || strings.IndexFunc(r.Target, reviewtext.UnsafeRune) >= 0 ||
		strings.IndexFunc(r.Diff, func(c rune) bool { return c != '\n' && reviewtext.UnsafeRune(c) }) >= 0 ||
		r.ResultBytes < 0 || r.ResultBytes > WriteLimit || r.Mode > 0777 ||
		(r.PriorBytes != nil && (*r.PriorBytes < 0 || *r.PriorBytes > WriteReviewPreLimit)) ||
		(!r.Complete && !strings.HasSuffix(r.Diff, diffTruncated)) {
		return false
	}
	switch r.Action {
	case "create":
		return r.Tool == "write_file" && r.PriorBytes == nil && r.Matches == 0 && r.Mode == 0600
	case "overwrite":
		return r.Tool == "write_file" && r.PriorBytes != nil && r.Matches == 0
	case "edit":
		return r.Tool == "edit_file" && r.PriorBytes != nil && r.Matches == 1
	}
	return false
}


func writeDiff(target string, pre, post string, absent bool) (string, bool) {
	lines := func(s string) []string {
		out := strings.SplitAfter(s, "\n")
		if out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		return out
	}
	a, b := lines(pre), lines(post)
	var prefix, suffix int
	for prefix < min(len(a), len(b)) && a[prefix] == b[prefix] {
		prefix++
	}
	for suffix < min(len(a), len(b))-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	start := max(0, prefix-3)
	endA, endB := len(a)-suffix, len(b)-suffix
	contextEnd := min(3, suffix)
	oldName := "a/" + target
	if absent {
		oldName = "/dev/null"
	}
	rangeAt := func(end int) string {
		n := end + contextEnd - start
		if n == 0 {
			return fmt.Sprintf("%d,0", start)
		}
		return fmt.Sprintf("%d,%d", start+1, n)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ b/%s\n@@ -%s +%s @@\n", oldName, target, rangeAt(endA), rangeAt(endB))
	add := func(marker string, lines []string) bool {
		for _, line := range lines {
			body, newline := strings.CutSuffix(line, "\n")
			end := "\n"
			if !newline {
				end += "\\ No newline at end of file\n"
			}
			room := writeDiffLimit - out.Len() - len(marker) - len(end)
			if room < 0 {
				return false
			}
			body, fits := reviewtext.Escape(body, room)
			if !fits {
				return false
			}
			out.WriteString(marker + body + end)
		}
		return true
	}
	if add(" ", a[start:prefix]) && add("-", a[prefix:endA]) && add("+", b[prefix:endB]) && add(" ", a[endA:endA+contextEnd]) {
		return out.String(), true
	}
	s := out.String()
	if len(s)+len(diffTruncated) > writeDiffLimit {
		s = s[:strings.LastIndexByte(s[:writeDiffLimit-len(diffTruncated)], '\n')+1]
	}
	return s + diffTruncated, false
}

func ReviewWrite(plan WritePlan, before, post string) (WritePlan, WriteReview) {
	plan.Format = WriteFormat
	r := WriteReview{Tool: plan.Tool, Action: "create", ResultBytes: plan.Post.Length, Mode: plan.Post.Mode}
	if plan.Pre.WriteImage != nil {
		r.Action, r.PriorBytes = "overwrite", &plan.Pre.Length
	}
	if plan.Tool == "edit_file" {
		r.Action, r.Matches = "edit", 1
	}
	r.Target, _ = reviewtext.Escape(plan.Path, 6*256)
	r.Diff, r.Complete = writeDiff(r.Target, before, post, plan.Pre.WriteImage == nil)
	plan.ReviewSHA256 = digest(string(mustJSON(r)))
	return plan, r
}

func WriteVariant(raw json.RawMessage) bool {
	var h struct {
		Format string `json:"format"`
	}
	return json.Unmarshal(raw, &h) == nil && h.Format == WriteFormat
}

func CheckedWriteReview(operation, review json.RawMessage) (p WritePlan, r WriteReview, ok bool) {
	if len(operation) > 4096 || len(review) > 64<<10 || json.Unmarshal(operation, &p) != nil || json.Unmarshal(review, &r) != nil ||
		p.Format != WriteFormat || p.Version != 1 || p.Authority == "" || p.Scope == "" || !r.Valid() || r.Tool != p.Tool ||
		!strictjson.Equal(operation, mustJSON(p)) || !strictjson.Equal(review, mustJSON(r)) || p.ReviewSHA256 != digest(string(mustJSON(r))) {
		return
	}
	normalized, validPath := Path(p.Path)
	if !validPath || normalized != p.Path {
		return
	}
	if p.Pre.WriteImage != nil && (p.Pre.Mode != p.Post.Mode || p.Pre.UID != p.Post.UID || p.Pre.GID != p.Post.GID) {
		return
	}
	if p.Tool == "write_file" && (p.Args.Content == nil || p.Args.Content.SHA256 != p.Post.SHA256 || int64(p.Args.Content.Length) != p.Post.Length) {
		return
	}
	target, _ := reviewtext.Escape(p.Path, 6*256)
	if r.Target != target || r.ResultBytes != p.Post.Length || r.Mode != p.Post.Mode || (r.PriorBytes == nil) != (p.Pre.WriteImage == nil) ||
		(r.PriorBytes != nil && *r.PriorBytes != p.Pre.Length) {
		return
	}
	return p, r, true
}

func (a WriteArgs) Output(name string, pre WritePre, before string) (string, string) {
	if name == "write_file" {
		return a.content, ""
	}
	at := strings.Index(before, a.old)
	if pre.WriteImage == nil || at < 0 || strings.Contains(before[at+1:], a.old) {
		return "", "workspace_edit_matches"
	}
	if len(before)-len(a.old)+len(a.replacement) > WriteLimit {
		return "", WriteSizeCode
	}
	return before[:at] + a.replacement + before[at+len(a.old):], ""
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
