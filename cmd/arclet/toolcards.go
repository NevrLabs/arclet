package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync"

	"github.com/NevrLabs/arclet/internal/engine"
	acp "github.com/coder/acp-go-sdk"
)

func encodeToolCardLive(live *liveTurn, editor bool) ([]byte, error) {
	limit := gatewayBodyLimit
	if editor {
		limit -= editorCallAdditionLimit
	}
	body, err := json.Marshal(live)
	if err == nil && len(body)+1 >= limit {
		for i := range live.Tools {
			live.Tools[i].Diff = nil
		}
		body, err = json.Marshal(live)
	}
	if err != nil || len(body)+1 >= limit {
		return nil, errors.New("live turn exceeds response limit")
	}
	return append(body, '\n'), nil
}

type acpToolCards map[string]engine.ToolCard

// Only unsettled history snapshots need a handoff. The existing approval
// recovery runs after the load response; it consumes the exact request once.
var replayedToolCards sync.Map // acpCardHandoff -> acpToolCards

type acpCardHandoff struct {
	pilot *acpPilot
	ref   acpTurnRef
}

func (a *acpPilot) replayToolCards(ctx context.Context, ref acpTurnRef, active bool) error {
	base := "http://arclet/session/" + string(ref.Session)
	var live liveTurn
	if err := exchange(ctx, a.client, http.MethodGet, (liveCursor{}).endpoint(base, ref.Request), nil, &live); err != nil {
		if errors.Is(err, gatewayStatus(http.StatusNotFound)) {
			return nil // No native live record; do not make up cards.
		}
		return err
	}
	if live.Request != ref.Request {
		return errors.New("gateway returned a different request")
	}
	if len(live.Tools) == 0 {
		return nil
	}
	cards := make(acpToolCards)
	if err := cards.emit(live, func(u acp.SessionUpdate) error { return a.sessionUpdate(ctx, ref.Session, u) }); err != nil {
		return err
	}
	if active {
		a.mu.Lock()
		state := a.sessions[ref.Session]
		recoverable := state != nil && state.loading && state.request == ref.Request
		a.mu.Unlock()
		if recoverable {
			key := acpCardHandoff{a, ref}
			replayedToolCards.Store(key, cards)
			context.AfterFunc(a.ctx, func() { replayedToolCards.Delete(key) })
		}
	}
	return nil
}

func (cards acpToolCards) emit(live liveTurn, send func(acp.SessionUpdate) error) error {
	for _, card := range live.Tools {
		id := acp.ToolCallId(card.ID)
		last, seen := cards[card.ID]
		if !seen {
			// A terminal first sighting still has a start, but no invented
			// in-progress observation. Do not use WithStartLocations: it adds rawInput.
			start := card
			start.Status, start.Diff = "pending", nil
			if err := send(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{
				ToolCallId: id, Title: start.Title, Kind: acp.ToolKind(start.Kind),
				Status: acp.ToolCallStatus(start.Status), Locations: toolCallLocations(start.Locations),
			}}); err != nil {
				return err
			}
			last = start
			cards[card.ID] = start
		}
		// A retry can go back to ready or sleep. Keep the observed phase until
		// a durable child verdict arrives, never infer one from the root.
		if terminalToolCard(last.Status) && last.Status != card.Status {
			continue
		}
		if last.Status == "in_progress" && card.Status == "pending" {
			card.Status = last.Status
		}
		patch := acp.SessionToolCallUpdate{ToolCallId: id}
		statusChanged := card.Status != last.Status
		locationsChanged := !reflect.DeepEqual(card.Locations, last.Locations)
		diffChanged := card.Status == "completed" && card.Diff != nil && !reflect.DeepEqual(card.Diff, last.Diff)
		if statusChanged {
			patch.Status = acp.PatchSet(acp.ToolCallStatus(card.Status))
		}
		if locationsChanged {
			patch.Locations = acp.PatchSet(toolCallLocations(card.Locations))
		}
		if diffChanged {
			d := card.Diff
			patch.Content = acp.PatchSet([]acp.ToolCallContent{{Diff: &acp.ToolCallContentDiff{
				Type: "diff", Path: d.Path, OldText: d.OldText, NewText: d.NewText,
			}}})
		} else {
			card.Diff = last.Diff
		}
		if statusChanged || locationsChanged || diffChanged {
			if err := send(acp.SessionUpdate{ToolCallUpdate: &patch}); err != nil {
				return err
			}
			cards[card.ID] = card
		}
	}
	if live.terminal() {
		for _, card := range cards {
			if !terminalToolCard(card.Status) {
				return errors.New("gateway did not confirm a terminal tool result")
			}
		}
	}
	return nil
}

func terminalToolCard(status string) bool {
	return status == "completed" || status == "failed"
}

func toolCallLocations(locations []engine.ToolCardLocation) []acp.ToolCallLocation {
	out := make([]acp.ToolCallLocation, 0, len(locations))
	for _, loc := range locations {
		entry := acp.ToolCallLocation{Path: loc.Path}
		if loc.Line >= 1 {
			entry.Line = acp.Ptr(loc.Line)
		}
		out = append(out, entry)
	}
	return out
}
