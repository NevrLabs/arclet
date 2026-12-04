package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// T3 renders only the permission tool-call title, so an approval card must
// carry the entire review there. These assert the frame the bridge sends.

type reviewCard struct {
	SessionID string `json:"sessionId"`
	Options   []struct {
		Kind     string `json:"kind"`
		Name     string `json:"name"`
		OptionID string `json:"optionId"`
	} `json:"options"`
	ToolCall struct {
		ToolCallID string `json:"toolCallId"`
		Title      string `json:"title"`
		Content    []struct {
			Type    string `json:"type"`
			Content struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	} `json:"toolCall"`
}

func decodeReviewCard(t *testing.T, raw json.RawMessage) reviewCard {
	t.Helper()
	if raw == nil {
		t.Fatal("no permission frame")
	}
	var card reviewCard
	if err := json.Unmarshal(raw, &card); err != nil {
		t.Fatalf("permission frame: %v: %s", err, raw)
	}
	return card
}

func reviewView(t *testing.T, review string) approvalView {
	t.Helper()
	return approvalView{
		approvalAnswer: approvalAnswer{Task: "7", Wait: 3, Bind: strings.Repeat("a", 64)},
		Request:        "00000000-0000-4000-8000-000000000000",
		Deadline:       time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		Review:         json.RawMessage(review),
	}
}

func offerOptions(allow string) []acp.PermissionOption {
	return []acp.PermissionOption{
		{Kind: acp.PermissionOptionKindAllowOnce, Name: "Allow once", OptionId: acp.PermissionOptionId(allow)},
		{Kind: acp.PermissionOptionKindRejectOnce, Name: "Reject once", OptionId: "reject:1"},
	}
}

// TestACPReviewCardCarriesFullReview covers all three producers: the workspace
// diff, the generic tool-call argument preview and the memory text.
func TestACPReviewCardCarriesFullReview(t *testing.T) {
	diff := "--- /dev/null\n+++ b/a.txt\n@@ -0,0 +1,1 @@\n+hi\n"
	for _, tc := range []struct {
		name, review, text string
	}{
		{"workspace diff",
			`{"tool":"write_file","action":"create","target":"a.txt","prior_bytes":null,"result_bytes":3,` +
				`"edit_count":0,"mode":384,"diff":"--- /dev/null\n+++ b/a.txt\n@@ -0,0 +1,1 @@\n+hi\n","review_complete":true}`,
			diff},
		{"tool call args",
			`{"tool":"schedule_create","args_preview":"{\"in\":\"5m\"}"}`,
			`{"in":"5m"}`},
		{"memory text",
			`{"tool":"memory","action":"add","kind":"user","id":"1","text":"likes tea","review_complete":true}`,
			"likes tea"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := reviewView(t, tc.review)
			review, complete, ok := view.fullReview()
			if !ok || !complete || review.title == "" || review.text != tc.text {
				t.Fatalf("fullReview = %+v, complete %v, ok %v; want text %q", review, complete, ok, tc.text)
			}
			params, offered := approvalCard("session", offerOptions("allow:1"), "approval:7:3", review, complete, true)
			card := decodeReviewCard(t, params)
			if !offered || len(card.Options) != 2 || card.Options[0].Kind != string(acp.PermissionOptionKindAllowOnce) {
				t.Fatalf("options = %+v, want allow once then reject once", card.Options)
			}
			if card.ToolCall.Title != review.title+"\n\n"+tc.text {
				t.Fatalf("title = %q, want header and the whole review %q", card.ToolCall.Title, review.title+"\n\n"+tc.text)
			}
			if len(card.ToolCall.Content) != 1 || card.ToolCall.Content[0].Type != "content" ||
				card.ToolCall.Content[0].Content.Text != tc.text {
				t.Fatalf("content = %+v, want the unchanged text block %q", card.ToolCall.Content, tc.text)
			}
		})
	}
}

// TestACPReviewCardRejectOnly keeps an incomplete review Reject-only with the
// header alone, exactly as before this change.
func TestACPReviewCardRejectOnly(t *testing.T) {
	view := reviewView(t, `{"tool":"write_file","action":"create","target":"a.txt","prior_bytes":null,`+
		`"result_bytes":3,"edit_count":0,"mode":384,"diff":"--- /dev/null\n+++ b/a.txt\n… [diff truncated]","review_complete":false}`)
	review, complete, ok := view.fullReview()
	if !ok || complete {
		t.Fatalf("fullReview = %+v, complete %v, ok %v; want an incomplete review", review, complete, ok)
	}
	params, offered := approvalCard("session", offerOptions("allow:1"), "approval:7:3", review, complete, true)
	card := decodeReviewCard(t, params)
	if offered || len(card.Options) != 1 || card.Options[0].Kind != string(acp.PermissionOptionKindRejectOnce) {
		t.Fatalf("options = %+v, want reject only", card.Options)
	}
	if card.ToolCall.Title != review.title {
		t.Fatalf("title = %q, want the header alone %q", card.ToolCall.Title, review.title)
	}
}

// TestACPReviewCardMaxReviewFits pins the real bound: the largest review a
// producer can emit (memory's 12 KiB text, here in its worst JSON-escaping
// shape too) still fits the frame with Allow offered.
func TestACPReviewCardMaxReviewFits(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"plain", strings.Repeat("x", 12<<10)},
		{"escaped", strings.Repeat(`\"`, 6<<10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review := approvalText{title: "memory: replace user #1 (expires 2026-12-04T12:00:00Z)", text: tc.text}
			params, offered := approvalCard("session", offerOptions("allow:1"), "approval:7:3", review, true, true)
			card := decodeReviewCard(t, params)
			if !offered || card.ToolCall.Title != review.title+"\n\n"+tc.text {
				t.Fatalf("12 KiB review: offered %v, title %d bytes, want the header and the whole text", offered, len(card.ToolCall.Title))
			}
			if len(params)+1 > maxACPFrameBytes {
				t.Fatalf("frame = %d bytes, over the %d-byte guard", len(params)+1, maxACPFrameBytes)
			}
		})
	}
}

// TestACPReviewCardOversize refuses Allow rather than truncate a review the
// peer cannot render in full.
func TestACPReviewCardOversize(t *testing.T) {
	text := strings.Repeat("x", 100<<10)
	review := approvalText{title: "memory: add user #1 (expires 2026-12-04T12:00:00Z)", text: text}
	params, offered := approvalCard("session", offerOptions("allow:1"), "approval:7:3", review, true, true)
	card := decodeReviewCard(t, params)
	if offered || len(card.Options) != 1 || card.Options[0].Kind != string(acp.PermissionOptionKindRejectOnce) {
		t.Fatalf("options = %+v, want reject only", card.Options)
	}
	if card.ToolCall.Title != review.title {
		t.Fatalf("title = %d bytes %q..., want the header alone", len(card.ToolCall.Title), card.ToolCall.Title)
	}
	if len(card.ToolCall.Content) != 1 || card.ToolCall.Content[0].Content.Text != text {
		t.Fatalf("content changed: want the whole %d-byte review", len(text))
	}
	if len(params)+1 > maxACPFrameBytes {
		t.Fatalf("frame = %d bytes, over the %d-byte guard", len(params)+1, maxACPFrameBytes)
	}
}
