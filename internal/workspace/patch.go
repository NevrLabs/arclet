package workspace

// S28 pure core for the patch tool (docs/plans/patch-tool-design.md §4–§5,
// §7.2): grammar, limits, matching, post-image build, and the PatchPlan bind.
// No engine, database or filesystem access; the engine classifies targets and
// supplies the snapshots.
import (
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/NevrLabs/arclet/internal/strictjson"
)

const (
	PatchFormat    = "workspace-patch/v1"
	PatchTextLimit = 12 << 10 // decoded patch text
	PatchPlanCap   = 32 << 10 // serialized plan bound, keyed by format
	patchHunkLimit = 32       // hunks per patch, all files
	patchFileLimit = 8        // files per patch
)

func IsPatch(name string) bool { return name == "patch" }

type PatchArgs struct{ Patch string }

// DecodePatchArgs re-checks the encoded 16 KiB adapter ceiling and the
// decoded 12 KiB text cap (§4.1); both refuse patch_too_large with hint split.
func DecodePatchArgs(raw string) (PatchArgs, string, string) {
	if len(raw) > strictjson.MaxToolArguments {
		return PatchArgs{}, "patch_too_large", "split"
	}
	var a PatchArgs
	fields, ok := strictjson.Fields(json.RawMessage(raw))
	if !ok || len(fields) != 1 || !strictjson.String(fields["patch"], &a.Patch) {
		return a, "workspace_invalid_args", ""
	}
	if len(a.Patch) > PatchTextLimit {
		return a, "patch_too_large", "split"
	}
	return a, "", ""
}

// PatchRefusal is the model-visible fixed-shape error (§5.3); zero indices
// are omitted by the engine's outcome builder.
type PatchRefusal struct {
	Code string
	File int // 1-based file index in patch text order
	Hunk int // 1-based hunk index in patch text order
	Line int // 1-based patch text line
	Hint string
}

// PatchOp is one parsed file section. Delete and Move parse and are refused
// before any wait, intent or I/O (§6), so only update and add reach planning.
type PatchOp struct {
	Kind  string // update | add
	Path  string // cleaned workspace path
	Hunks []PatchHunk
	Add   []string // "+" line bodies for add
	File  int      // 1-based index in patch text order
	Line  int      // 1-based patch text line of the section marker
}

type PatchBody struct {
	Kind byte // ' ', '-', '+'
	Text string
}

type PatchHunk struct {
	Anchor string
	Body   []PatchBody // hunk body lines in patch text order (§5.1.1)
	Index  int         // 1-based index across the whole patch
	Line   int         // 1-based patch text line of the @@ header
}

// searchReplace returns S and R in the hunk's own line order.
func (h *PatchHunk) searchReplace() (search, replace []string) {
	for _, b := range h.Body {
		if b.Kind != '+' {
			search = append(search, b.Text)
		}
		if b.Kind != '-' {
			replace = append(replace, b.Text)
		}
	}
	return
}

// ParsePatch implements the exact §4 grammar; every deviation is one closed
// refusal with its 1-based position. Hunk precedence (§4): no body line is
// patch_syntax, context-only is patch_hunk_noop, "+"-only without context is
// patch_hunk_no_context, one code each.
func ParsePatch(text string) ([]PatchOp, *PatchRefusal) {
	if strings.IndexByte(text, '\r') >= 0 {
		return nil, &PatchRefusal{Code: "patch_crlf"}
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1] // a single trailing LF is allowed
	}
	if len(lines) == 0 || lines[0] != "*** Begin Patch" {
		return nil, &PatchRefusal{Code: "patch_syntax", Line: 1}
	}
	if len(lines) < 2 || lines[len(lines)-1] != "*** End Patch" {
		return nil, &PatchRefusal{Code: "patch_syntax", Line: len(lines) + 1}
	}
	if len(lines) == 2 {
		return nil, &PatchRefusal{Code: "patch_noop"}
	}
	var ops []PatchOp
	hunks := 0
	closeOp := func() *PatchRefusal {
		if len(ops) == 0 {
			return nil
		}
		op := &ops[len(ops)-1]
		if op.Kind == "update" {
			h := lastHunk(op)
			if h == nil {
				return &PatchRefusal{Code: "patch_syntax", File: op.File, Line: op.Line + 1}
			}
			var context, minus, plus int
			for _, b := range h.Body {
				switch b.Kind {
				case ' ':
					context++
				case '-':
					minus++
				default:
					plus++
				}
			}
			if len(h.Body) == 0 {
				return &PatchRefusal{Code: "patch_syntax", File: op.File, Hunk: h.Index, Line: h.Line}
			}
			if minus == 0 && plus == 0 {
				return &PatchRefusal{Code: "patch_hunk_noop", File: op.File, Hunk: h.Index}
			}
			if context == 0 && minus == 0 {
				return &PatchRefusal{Code: "patch_hunk_no_context", File: op.File, Hunk: h.Index}
			}
			search, replace := h.searchReplace()
			if slices.Equal(search, replace) {
				return &PatchRefusal{Code: "patch_hunk_noop", File: op.File, Hunk: h.Index}
			}
		} else if len(op.Add) == 0 {
			return &PatchRefusal{Code: "patch_syntax", File: op.File, Line: op.Line + 1}
		}
		return nil
	}
	for n := 2; n < len(lines); n++ {
		line := lines[n-1] // 1-based patch text line n
		switch {
		case strings.HasPrefix(line, "*** Update File: "), strings.HasPrefix(line, "*** Add File: "):
			if r := closeOp(); r != nil {
				return nil, r
			}
			if len(ops) >= patchFileLimit {
				return nil, &PatchRefusal{Code: "patch_too_many_files"}
			}
			prefix, kind := "*** Update File: ", "update"
			if strings.HasPrefix(line, "*** Add File: ") {
				prefix, kind = "*** Add File: ", "add"
			}
			p, ok := Path(strings.TrimPrefix(line, prefix))
			if !ok {
				return nil, &PatchRefusal{Code: "patch_path_refused", File: len(ops) + 1, Line: n}
			}
			ops = append(ops, PatchOp{Kind: kind, Path: p, File: len(ops) + 1, Line: n})
		case strings.HasPrefix(line, "*** Delete File: "), strings.HasPrefix(line, "*** Move File: "):
			return nil, &PatchRefusal{Code: "patch_op_unsupported", File: len(ops) + 1, Line: n}
		case strings.HasPrefix(line, "***"):
			return nil, &PatchRefusal{Code: "patch_syntax", Line: n}
		case line == "@@" || strings.HasPrefix(line, "@@ "):
			cur := len(ops) - 1
			if cur < 0 || ops[cur].Kind != "update" {
				return nil, &PatchRefusal{Code: "patch_syntax", Line: n}
			}
			if h := lastHunk(&ops[cur]); h != nil {
				if r := closeOp(); r != nil {
					return nil, r
				}
			}
			anchor := ""
			if strings.HasPrefix(line, "@@ ") {
				anchor = strings.TrimSuffix(line[3:], " @@")
				if anchor == "" || anchor == "@@" {
					return nil, &PatchRefusal{Code: "patch_syntax", File: len(ops), Line: n}
				}
			}
			hunks++
			if hunks > patchHunkLimit {
				return nil, &PatchRefusal{Code: "patch_too_many_hunks"}
			}
			ops[cur].Hunks = append(ops[cur].Hunks, PatchHunk{Anchor: anchor, Index: hunks, Line: n})
		case len(line) >= 1 && (line[0] == ' ' || line[0] == '-' || line[0] == '+'):
			cur := len(ops) - 1
			if cur < 0 {
				return nil, &PatchRefusal{Code: "patch_syntax", File: 1, Line: n}
			}
			if ops[cur].Kind == "add" {
				if line[0] != '+' {
					return nil, &PatchRefusal{Code: "patch_syntax", File: cur + 1, Line: n}
				}
				ops[cur].Add = append(ops[cur].Add, line[1:])
				continue
			}
			h := lastHunk(&ops[cur])
			if h == nil {
				return nil, &PatchRefusal{Code: "patch_syntax", File: cur + 1, Line: n}
			}
			h.Body = append(h.Body, PatchBody{Kind: line[0], Text: line[1:]})
		default:
			return nil, &PatchRefusal{Code: "patch_syntax", File: len(ops), Line: n}
		}
	}
	if r := closeOp(); r != nil {
		return nil, r
	}
	if len(ops) == 0 {
		return nil, &PatchRefusal{Code: "patch_noop"}
	}
	if r := duplicatePatchPath(ops); r != nil {
		return nil, r
	}
	return ops, nil
}

func lastHunk(op *PatchOp) *PatchHunk {
	if len(op.Hunks) == 0 {
		return nil
	}
	return &op.Hunks[len(op.Hunks)-1]
}

// Duplicate targets (case-insensitive, after cleaning) and path-set aliasing
// (one entry the parent-as-file of another) refuse the whole patch (§5.2).
func duplicatePatchPath(ops []PatchOp) *PatchRefusal {
	for i := range ops {
		for j := 0; j < i; j++ {
			a, b := strings.ToLower(ops[i].Path), strings.ToLower(ops[j].Path)
			if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
				return &PatchRefusal{Code: "patch_duplicate_path", File: i + 1}
			}
		}
	}
	return nil
}

// PatchEntryInput is the engine's classification of one target (§7.3 step 2).
type PatchEntryInput struct {
	Path     string
	Parent   [2]uint64
	Pre      WritePre
	PreStamp WriteStamp
	PreText  string
}

// PatchPlanHunk records the matched shape of one hunk for the plan (§7.2).
type PatchPlanHunk struct {
	StartLine     int    `json:"start_line"`
	NContext      int    `json:"n_context"`
	NMinus        int    `json:"n_minus"`
	NPlus         int    `json:"n_plus"`
	SearchSHA256  string `json:"search_sha256"`
	ReplaceSHA256 string `json:"replace_sha256"`
}

type PatchEntryPlan struct {
	Idx    int             `json:"idx"`
	Kind   string          `json:"kind"`
	Path   string          `json:"path"`
	Parent [2]uint64       `json:"parent_dev_ino"`
	Pre    WritePre        `json:"pre"`
	Post   WriteImage      `json:"post"`
	Hunks  []PatchPlanHunk `json:"hunks,omitempty"`
}

type PatchPlan struct {
	Format       string           `json:"format"`
	Tool         string           `json:"tool"`
	Version      int              `json:"version"`
	Authority    string           `json:"authority"`
	Scope        string           `json:"scope"`
	Entries      []PatchEntryPlan `json:"entries"`
	PatchSHA256  string           `json:"patch_sha256"`
	ReviewSHA256 string           `json:"review_sha256,omitempty"`
}

// Bind is the domain-separated operation bind (§7.2), same technique as the
// single-file WritePlan.
func (p PatchPlan) Bind() string {
	return digest("arclet:" + PatchFormat + "\x00" + string(mustJSON(p)))
}

// PatchDigest digests the raw patch text for the plan's patch_sha256 field
// and for replay validation against the immutable task input.
func PatchDigest(text string) string { return digest(text) }

// MatchEntry re-runs the matcher for one Update entry against a snapshot the
// engine supplies; the recovery path uses it to rebuild post-images from the
// immutable task input (§7.5).
func MatchEntry(op PatchOp, in PatchEntryInput) (string, PatchEntryPlan, *PatchRefusal) {
	return matchUpdate(op, in, op.File)
}

// PlanPatch matches every hunk against the original pre-image and builds every
// post-image in memory (§5, §7.3 step 3). Any failure refuses the whole patch.
// It returns one post text per entry, in input order. Matching hunks on the
// original makes hunks order-independent and overlap detectable (§5.1.2).
func PlanPatch(ops []PatchOp, inputs []PatchEntryInput, tool string, version int, authority, scope, patchDigest string) (PatchPlan, []string, *PatchRefusal) {
	plan := PatchPlan{Format: PatchFormat, Tool: tool, Version: version, Authority: authority, Scope: scope, PatchSHA256: patchDigest}
	posts := make([]string, 0, len(ops))
	for i, op := range ops {
		in := inputs[i]
		if in.Pre.WriteImage != nil && in.Pre.Length > WriteLimit {
			return PatchPlan{}, nil, &PatchRefusal{Code: WriteSizeCode}
		}
		switch op.Kind {
		case "add":
			if strings.HasPrefix(op.Add[0], "\uFEFF") {
				return PatchPlan{}, nil, &PatchRefusal{Code: "patch_file_bom", File: op.File}
			}
			content := ""
			for _, line := range op.Add {
				content += line + "\n"
			}
			if len(content) > WriteLimit {
				return PatchPlan{}, nil, &PatchRefusal{Code: WriteSizeCode}
			}
			plan.Entries = append(plan.Entries, PatchEntryPlan{
				Idx: i + 1, Kind: "add", Path: op.Path, Parent: in.Parent, Pre: in.Pre,
				Post: WriteImage{Length: int64(len(content)), SHA256: digest(content), Mode: 0600, UID: uint32(os.Geteuid()), GID: uint32(os.Getegid())},
			})
			posts = append(posts, content)
		case "update":
			post, entry, r := matchUpdate(op, in, i+1)
			if r != nil {
				return PatchPlan{}, nil, r
			}
			plan.Entries = append(plan.Entries, entry)
			posts = append(posts, post)
		default:
			return PatchPlan{}, nil, &PatchRefusal{Code: "patch_op_unsupported", File: op.File}
		}
	}
	// §4.1: the SUM of pre-images across the patch is capped at 1 MiB - one
	// journal row set must fit the existing install budget.
	var preSum int64
	for i, op := range ops {
		if op.Kind == "update" {
			preSum += inputs[i].Pre.Length
		}
	}
	if preSum > WriteLimit {
		return PatchPlan{}, nil, &PatchRefusal{Code: WriteSizeCode}
	}
	return plan, posts, nil
}

// matchUpdate resolves every hunk of one Update entry against the original
// pre-image (§5.1): unique whole-line match, anchor narrowing, byte-interval
// overlap and order, then builds the post-image once (§5.1.9).
func matchUpdate(op PatchOp, in PatchEntryInput, idx int) (string, PatchEntryPlan, *PatchRefusal) {
	no := func(code string, hunk int) (string, PatchEntryPlan, *PatchRefusal) {
		return "", PatchEntryPlan{}, &PatchRefusal{Code: code, File: op.File, Hunk: hunk}
	}
	if strings.HasPrefix(in.PreText, "\uFEFF") {
		return no("patch_file_bom", 0)
	}
	if len(in.PreText) == 0 {
		return no("patch_file_empty", 0)
	}
	if strings.IndexByte(in.PreText, '\r') >= 0 {
		return no("patch_file_crlf", 0)
	}
	raw := strings.SplitAfter(in.PreText, "\n")
	if len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	terminated := make([]bool, len(raw))
	for k, line := range raw {
		terminated[k] = strings.HasSuffix(line, "\n")
	}
	content := make([]string, len(raw))
	for k, line := range raw {
		content[k] = strings.TrimSuffix(line, "\n")
	}
	type piece struct {
		start, end int // byte offsets into the pre-image
		text       string
	}
	var pieces []piece
	hunkPlans := make([]PatchPlanHunk, 0, len(op.Hunks))
	for hi := range op.Hunks {
		h := &op.Hunks[hi]
		search, replace := h.searchReplace()
		from := 0
		if h.Anchor != "" {
			var at []int
			for k := range content {
				if content[k] == h.Anchor {
					at = append(at, k)
				}
			}
			if len(at) != 1 {
				return no("patch_hunk_anchor", h.Index)
			}
			from = at[0] + 1
		}
		found, count := -1, 0
	scan:
		for k := from; k+len(search) <= len(content); k++ {
			for m, s := range search {
				if content[k+m] != s {
					continue scan
				}
			}
			found, count = k, count+1
		}
		if count != 1 {
			if count == 0 {
				for _, line := range content {
					if len(line) > PatchTextLimit {
						return no("patch_line_too_long", h.Index)
					}
				}
				return no("patch_hunk_not_found", h.Index)
			}
			return no("patch_hunk_ambiguous", h.Index)
		}
		if !terminated[found+len(search)-1] {
			return no("patch_file_no_eol", h.Index)
		}
		start := 0
		for k := 0; k < found; k++ {
			start += len(raw[k])
		}
		end := start
		for k := found; k < found+len(search); k++ {
			end += len(raw[k])
		}
		for _, p := range pieces {
			if start < p.end && p.start < end {
				return no("patch_hunk_overlap", h.Index)
			}
		}
		if len(pieces) > 0 && start < pieces[len(pieces)-1].start {
			return no("patch_hunk_order", h.Index)
		}
		text := ""
		for _, line := range replace {
			text += line + "\n"
		}
		pieces = append(pieces, piece{start: start, end: end, text: text})
		var nContext, nMinus, nPlus int
		for _, b := range h.Body {
			switch b.Kind {
			case ' ':
				nContext++
			case '-':
				nMinus++
			default:
				nPlus++
			}
		}
		hunkPlans = append(hunkPlans, PatchPlanHunk{
			StartLine:     found + 1,
			NContext:      nContext,
			NMinus:        nMinus,
			NPlus:         nPlus,
			SearchSHA256:  digest(strings.Join(search, "\n") + "\n"),
			ReplaceSHA256: digest(strings.Join(replace, "\n") + "\n"),
		})
	}
	post := ""
	at := 0
	for _, p := range pieces {
		post += in.PreText[at:p.start] + p.text
		at = p.end
	}
	post += in.PreText[at:]
	if post == in.PreText {
		return no("patch_hunk_noop", 0)
	}
	if len(post) > WriteLimit {
		return "", PatchEntryPlan{}, &PatchRefusal{Code: WriteSizeCode}
	}
	entry := PatchEntryPlan{
		Idx: idx, Kind: "update", Path: op.Path, Parent: in.Parent, Pre: in.Pre,
		Post:  WriteImage{Length: int64(len(post)), SHA256: digest(post), Mode: in.Pre.Mode, UID: in.Pre.UID, GID: in.Pre.GID},
		Hunks: hunkPlans,
	}
	return post, entry, nil
}
