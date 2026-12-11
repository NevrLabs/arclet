package workspace

// S28 pure-core table tests (design §4–§5, §7.2): grammar edges, the four
// chosen dialect refusals, limits, matching, and the domain-separated bind.
import (
	"fmt"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/strictjson"
)

func parseOK(t *testing.T, text string) []PatchOp {
	t.Helper()
	ops, r := ParsePatch(text)
	if r != nil {
		t.Fatalf("ParsePatch(%q) = %s, want acceptance", text, r.Code)
	}
	return ops
}

func hunkPre(path string) string {
	if path == "a.txt" {
		return "a-before\n"
	}
	return "b-before\n"
}

// §4.1: the SUM of pre-images across the patch is capped at 1 MiB.
func TestPatchPlanPreImageSum(t *testing.T) {
	ops := parseOK(t, patchFixtureText) // two updates + one add
	var inputs []PatchEntryInput
	for _, op := range ops {
		if op.Kind != "update" {
			inputs = append(inputs, PatchEntryInput{Path: op.Path})
			continue
		}
		inputs = append(inputs, PatchEntryInput{
			Path:    op.Path,
			Pre:     WritePre{WriteImage: &WriteImage{Length: 520 * 1024, Mode: 0644, UID: 1, GID: 1}},
			PreText: ("a-before
" if op.Path == "a.txt" else "b-before
") + strings.Repeat("filler line padding\n", 16384),
		})
	}
	// 2 x 512 KiB = 1 MiB + the add: over the sum, refused before any write.
	_, _, r := PlanPatch(ops, inputs, "patch", 1, "auth", "scope", PatchDigest("x"))
	if r == nil || r.Code != WriteSizeCode {
		t.Fatalf("pre-image sum over 1 MiB = %+v, want %s", r, WriteSizeCode)
	}
}

func planOne(t *testing.T, patch, pre string) (PatchPlan, string, *PatchRefusal) {
	t.Helper()
	ops := parseOK(t, patch)
	in := PatchEntryInput{
		Path:    ops[0].Path,
		Pre:     WritePre{WriteImage: &WriteImage{Length: int64(len(pre)), Mode: 0644, UID: 1, GID: 1}},
		PreText: pre,
	}
	plan, posts, r := PlanPatch(ops, []PatchEntryInput{in}, "patch", 1, "auth", "scope", PatchDigest(patch))
	if r != nil {
		return PatchPlan{}, "", r
	}
	return plan, posts[0], nil
}

func TestParsePatchAccepts(t *testing.T) {
	ops := parseOK(t, patchFixtureText)
	if len(ops) != 3 || ops[0].Kind != "update" || ops[1].Kind != "update" || ops[2].Kind != "add" {
		t.Fatalf("ops = %+v", ops)
	}
	if ops[0].Path != "a.txt" || ops[2].Path != "c.txt" {
		t.Fatalf("paths = %q %q", ops[0].Path, ops[2].Path)
	}
	if ops[2].Add == nil || len(ops[2].Add) != 1 || ops[2].Add[0] != "c-add" {
		t.Fatalf("add lines = %+v", ops[2].Add)
	}
	if ops[0].Hunks[0].Anchor != "" {
		t.Fatalf("bare @@ parsed an anchor %q", ops[0].Hunks[0].Anchor)
	}
	ops = parseOK(t, patchFixtureText[:len(patchFixtureText)-1]) // no trailing LF
	if len(ops) != 3 {
		t.Fatalf("no-trailing-LF patch refused: %+v", ops)
	}
	ops = parseOK(t, "*** Begin Patch\n*** Update File: d/e.txt\n@@ k\n-old\n+new\n*** End Patch\n")
	if len(ops) != 1 || ops[0].Path != "d/e.txt" || ops[0].Hunks[0].Anchor != "k" {
		t.Fatalf("nested path or anchor = %+v", ops)
	}
	ops = parseOK(t, "*** Begin Patch\n*** Update File: a.txt\n@@ a @@ b @@\n-old\n+new\n*** End Patch\n")
	if ops[0].Hunks[0].Anchor != "a @@ b" {
		t.Fatalf("anchor = %q, want \"a @@ b\"", ops[0].Hunks[0].Anchor)
	}
}

func TestParsePatchRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, text, code string
		file, hunk       int
	}{
		{"missing_begin", "*** End Patch\n", "patch_syntax", 0, 0},
		{"text_after_end", "*** Begin Patch\n*** End Patch\njunk\n", "patch_syntax", 0, 0},
		{"empty_after_begin", "*** Begin Patch\n", "patch_syntax", 0, 0},
		{"crlf", "*** Begin Patch\r\n*** End Patch\n", "patch_crlf", 0, 0},
		{"zero_files", "*** Begin Patch\n*** End Patch\n", "patch_noop", 0, 0},
		{"unknown_marker", "*** Begin Patch\n*** Nope: x\n*** End Patch\n", "patch_syntax", 0, 0},
		{"implicit_context", "*** Begin Patch\n*** Update File: a.txt\nold\n*** End Patch\n", "patch_syntax", 1, 0},
		{"no_hunk_start", "*** Begin Patch\n*** Update File: a.txt\n-old\n+new\n*** End Patch\n", "patch_syntax", 1, 0},
		{"no_newline_marker", "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+b\n\\ No newline at end of file\n*** End Patch\n", "patch_syntax", 1, 0},
		{"empty_body_line", "*** Begin Patch\n*** Update File: a.txt\n@@\n\n*** End Patch\n", "patch_syntax", 1, 0},
		{"delete_op", "*** Begin Patch\n*** Delete File: a.txt\n*** End Patch\n", "patch_op_unsupported", 1, 0},
		{"move_op", "*** Begin Patch\n*** Move File: a.txt -> b.txt\n*** End Patch\n", "patch_op_unsupported", 1, 0},
		{"absolute_path", "*** Begin Patch\n*** Add File: /etc/x\n+ y\n*** End Patch\n", "patch_path_refused", 1, 0},
		{"empty_hunk", "*** Begin Patch\n*** Update File: a.txt\n@@\n@@\n-a\n+b\n*** End Patch\n", "patch_syntax", 1, 1},
		{"context_only_hunk", "*** Begin Patch\n*** Update File: a.txt\n@@\n a\n*** End Patch\n", "patch_hunk_noop", 1, 1},
		{"plus_only_hunk", "*** Begin Patch\n*** Update File: a.txt\n@@\n+new\n*** End Patch\n", "patch_hunk_no_context", 1, 1},
		{"cancel_hunk", "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+a\n*** End Patch\n", "patch_hunk_noop", 1, 1},
		{"add_without_plus", "*** Begin Patch\n*** Add File: b.txt\n plain\n*** End Patch\n", "patch_syntax", 1, 0},
		{"empty_anchor", "*** Begin Patch\n*** Update File: a.txt\n@@ @@\n-a\n+b\n*** End Patch\n", "patch_syntax", 1, 0},
		{"update_without_hunk", "*** Begin Patch\n*** Update File: a.txt\n*** Update File: b.txt\n@@\n-a\n+b\n*** End Patch\n", "patch_syntax", 1, 0},
		{"duplicate_path", "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+b\n*** Update File: A.TXT\n@@\n-a\n+b\n*** End Patch\n", "patch_duplicate_path", 2, 0},
		{"parent_alias", "*** Begin Patch\n*** Add File: p\n+ x\n*** Add File: p/q\n+ y\n*** End Patch\n", "patch_duplicate_path", 2, 0},
		{"too_many_files", "*** Begin Patch\n" + buildNineFiles() + "*** End Patch\n", "patch_too_many_files", 0, 0},
		{"too_many_hunks", "*** Begin Patch\n*** Update File: a.txt\n" + strings.Repeat("@@\n-a\n+b\n", 33) + "*** End Patch\n", "patch_too_many_hunks", 0, 0},
	} {
		_, r := ParsePatch(tc.text)
		if r == nil {
			t.Fatalf("%s: accepted, want %s", tc.name, tc.code)
		}
		if r.Code != tc.code {
			t.Fatalf("%s: code = %s (%+v), want %s", tc.name, r.Code, *r, tc.code)
		}
		if tc.file != 0 && r.File != tc.file {
			t.Fatalf("%s: file = %d, want %d", tc.name, r.File, tc.file)
		}
		if tc.hunk != 0 && r.Hunk != tc.hunk {
			t.Fatalf("%s: hunk = %d, want %d", tc.name, r.Hunk, tc.hunk)
		}
	}
}

func TestPatchMatcher(t *testing.T) {
	const text = "*** Begin Patch\n*** Update File: a.txt\n@@\n-alpha\n+ALPHA\n@@ before\n-omega\n+OMEGA\n*** End Patch\n"
	plan, post, r := planOne(t, text, "alpha\nbefore\nomega\n")
	if r != nil {
		t.Fatalf("match refused: %s", r.Code)
	}
	if post != "ALPHA\nbefore\nOMEGA\n" {
		t.Fatalf("post = %q", post)
	}
	if plan.Entries[0].Post.Mode != 0644 || plan.Entries[0].Post.UID != 1 || plan.Entries[0].Post.GID != 1 {
		t.Fatalf("update must keep the pre-image identity: %+v", plan.Entries[0].Post)
	}
	if plan.Entries[0].Hunks[0].StartLine != 1 || plan.Entries[0].Hunks[1].StartLine != 3 {
		t.Fatalf("start lines = %d %d", plan.Entries[0].Hunks[0].StartLine, plan.Entries[0].Hunks[1].StartLine)
	}
	if plan.Entries[0].Hunks[0].NMinus != 1 || plan.Entries[0].Hunks[0].NPlus != 1 || plan.Entries[0].Hunks[1].NContext != 0 {
		t.Fatalf("hunk shapes = %+v", plan.Entries[0].Hunks)
	}
	if plan.Entries[0].Hunks[0].SearchSHA256 == plan.Entries[0].Hunks[0].ReplaceSHA256 {
		t.Fatal("search and replace digests must differ for a real change")
	}

	mustRefuse := func(patch, pre, code string, file, hunk int) {
		t.Helper()
		_, _, r := planOne(t, patch, pre)
		if r == nil || r.Code != code || r.File != file || r.Hunk != hunk {
			t.Fatalf("refusal = %+v, want %s file=%d hunk=%d", r, code, file, hunk)
		}
	}
	// Zero matches.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-nope\n+new\n*** End Patch\n", "alpha\n", "patch_hunk_not_found", 1, 1)
	// Two overlapping occurrences (identical adjacent lines count each start).
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-x\n+y\n*** End Patch\n", "x\nx\n", "patch_hunk_ambiguous", 1, 1)
	// Anchor absent and duplicated.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@ zzz\n-x\n+y\n*** End Patch\n", "x\n", "patch_hunk_anchor", 1, 1)
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@ x\n-x\n+y\n*** End Patch\n", "x\nx\n", "patch_hunk_anchor", 1, 1)
	// Anchor narrows the candidate set: two matches, one after the unique
	// anchor, resolve to exactly one.
	_, post, r = planOne(t, "*** Begin Patch\n*** Update File: a.txt\n@@ mid\n-x\n+y\n*** End Patch\n", "x\nmid\nx\n")
	if r != nil || post != "x\nmid\ny\n" {
		t.Fatalf("anchor narrowing: post=%q r=%v", post, r)
	}
	// Overlap: hunks sharing a context line intersect.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-x\n a\n+X\n@@\n a\n-b\n+B\n*** End Patch\n", "x\na\nb\n", "patch_hunk_overlap", 1, 2)
	// Same interval.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-x\n+y\n@@\n-x\n+z\n*** End Patch\n", "x\n", "patch_hunk_overlap", 1, 2)
	// Adjacent, non-overlapping hunks are fine.
	_, post, r = planOne(t, "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n@@\n-b\n+B\n*** End Patch\n", "a\nb\n")
	if r != nil || post != "A\nB\n" {
		t.Fatalf("adjacent hunks: post=%q r=%v", post, r)
	}
	// Text order must equal ascending start.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-b\n+B\n@@\n-a\n+A\n*** End Patch\n", "a\nb\n", "patch_hunk_order", 1, 2)
	// Hunks match the original: hunk 2 cannot use hunk 1's output.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+z\n@@\n-z\n+w\n*** End Patch\n", "a\n", "patch_hunk_not_found", 1, 2)
	// Whole-file no-op: the first cancelling hunk is refused at parse time,
	// so this one asserts the parser directly rather than via planOne.
	if _, r := ParsePatch("*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+a\n@@\n-b\n+b\n*** End Patch\n"); r == nil || r.Code != "patch_hunk_noop" || r.File != 1 || r.Hunk != 1 {
		t.Fatalf("whole-file no-op refusal = %+v", r)
	}
	// Trailing newline: touching an unterminated last line is refused.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-x\n+y\n*** End Patch\n", "head\nx", "patch_file_no_eol", 1, 1)
	// A hunk away from the unterminated last line is fine.
	_, post, r = planOne(t, "*** Begin Patch\n*** Update File: a.txt\n@@\n-head\n+HEAD\n*** End Patch\n", "head\nx")
	if r != nil || post != "HEAD\nx" {
		t.Fatalf("tail-preserving splice: post=%q r=%v", post, r)
	}
	// BOM, empty file, CRLF target.
	bomPatch := "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+b\n*** End Patch\n"
	mustRefuse(bomPatch, "\uFEFFa\n", "patch_file_bom", 1, 0)
	mustRefuse(bomPatch, "", "patch_file_empty", 1, 0)
	mustRefuse(bomPatch, "a\r\n", "patch_file_crlf", 1, 0)
	// Over-long line masks not_found.
	mustRefuse("*** Begin Patch\n*** Update File: a.txt\n@@\n-nope\n+b\n*** End Patch\n", strings.Repeat("x", PatchTextLimit+1)+"\n", "patch_line_too_long", 1, 1)
	// Pre-image over the per-entry WriteLimit.
	ops := parseOK(t, "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+b\n*** End Patch\n")
	in := PatchEntryInput{Path: ops[0].Path, Pre: WritePre{WriteImage: &WriteImage{Length: WriteLimit + 1, Mode: 0644}}}
	_, _, r = PlanPatch(ops, []PatchEntryInput{in}, "patch", 1, "auth", "scope", "0")
	if r == nil || r.Code != WriteSizeCode {
		t.Fatalf("pre-image cap = %v, want %s", r, WriteSizeCode)
	}
}

func TestPatchAddEntry(t *testing.T) {
	ops := parseOK(t, "*** Begin Patch\n*** Add File: n.txt\n+one\n+two\n*** End Patch\n")
	in := PatchEntryInput{Path: ops[0].Path}
	plan, posts, r := PlanPatch(ops, []PatchEntryInput{in}, "patch", 1, "auth", "scope", "0")
	if r != nil {
		t.Fatalf("add refused: %s", r.Code)
	}
	if posts[0] != "one\ntwo\n" {
		t.Fatalf("add post = %q", posts[0])
	}
	e := plan.Entries[0]
	if e.Pre.WriteImage != nil || e.Post.Mode != 0600 || e.Post.Length != 8 {
		t.Fatalf("add entry = %+v", e)
	}
	ops = parseOK(t, "*** Begin Patch\n*** Add File: n.txt\n+\uFEFFx\n*** End Patch\n")
	_, _, r = PlanPatch(ops, []PatchEntryInput{in}, "patch", 1, "auth", "scope", "0")
	if r == nil || r.Code != "patch_file_bom" {
		t.Fatalf("add BOM = %v, want patch_file_bom", r)
	}
}

func TestPatchPlanBind(t *testing.T) {
	plan, _, r := planOne(t, "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** End Patch\n", "a\n")
	if r != nil {
		t.Fatalf("plan refused: %s", r.Code)
	}
	if plan.Format != PatchFormat || plan.Bind() == "" {
		t.Fatalf("plan = %+v", plan)
	}
	stable := plan.Bind()
	plan.Scope = "other"
	if plan.Bind() == stable {
		t.Fatal("bind must change with any field change")
	}
	plan.Scope = "scope"
	if plan.Bind() != stable {
		t.Fatal("bind must be stable")
	}
	if len(mustJSON(plan)) > PatchPlanCap {
		t.Fatal("a one-entry plan must fit the 32 KiB bound")
	}
}

func TestDecodePatchArgs(t *testing.T) {
	if _, code, hint := DecodePatchArgs(`{"patch":"*** Begin Patch\n*** End Patch\n"}`); code != "" || hint != "" {
		t.Fatalf("valid args refused: %s %s", code, hint)
	}
	if _, code, _ := DecodePatchArgs(`{"patch":"x","extra":1}`); code != "workspace_invalid_args" {
		t.Fatalf("extra key = %s", code)
	}
	if _, code, _ := DecodePatchArgs(`{"patch":1}`); code != "workspace_invalid_args" {
		t.Fatalf("wrong type = %s", code)
	}
	big := `{"patch":"` + strings.Repeat("x", strictjson.MaxToolArguments) + `"}`
	if _, code, hint := DecodePatchArgs(big); code != "patch_too_large" || hint != "split" {
		t.Fatalf("encoded cap = %s %s", code, hint)
	}
	// Escape-heavy patch: decoded under 12 KiB, encoded over 16 KiB — the
	// encoded ceiling binds first (each decoded quote costs two raw bytes;
	// 8190 quotes decode under the cap, their JSON clears it).
	escapeHeavy := strings.Repeat("\\\"", 8190)
	if _, code, hint := DecodePatchArgs(`{"patch":"` + escapeHeavy + `"}`); code != "patch_too_large" || hint != "split" {
		t.Fatalf("escape-heavy cap = %s %s", code, hint)
	}
	// Decoded cap binds under the encoded ceiling.
	plain := `{"patch":"` + strings.Repeat("x", PatchTextLimit+4) + `"}`
	if len(plain) >= strictjson.MaxToolArguments {
		t.Fatal("fixture must stay under the encoded ceiling")
	}
	if _, code, hint := DecodePatchArgs(plain); code != "patch_too_large" || hint != "split" {
		t.Fatalf("decoded cap = %s %s", code, hint)
	}
}

func buildNineFiles() string {
	var b strings.Builder
	for i := 1; i <= 9; i++ {
		fmt.Fprintf(&b, "*** Add File: f%d\n+x\n", i)
	}
	return b.String()
}

const patchFixtureText = `*** Begin Patch
*** Update File: a.txt
@@
-a-before
+a-after
*** Update File: b.txt
@@
-b-before
+b-after
*** Add File: c.txt
+c-add
*** End Patch
`
