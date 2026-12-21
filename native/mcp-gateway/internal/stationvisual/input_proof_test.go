//go:build decklab_registry_slice

package stationvisual

import (
	"fmt"
	"testing"
)

func TestDocumentInputProof(t *testing.T) {
	capture := func(id string) Object {
		return Object{"tool": "capture_desktop", "ok": true, "replay_frame": id, "frame": Object{"id": id}}
	}
	var events []Object
	for i, keys := range [][]string{{"Super_L"}, nil, {"Return"}, {"Control_L", "n"}, nil} {
		id := fmt.Sprint(i)
		action, tool := "key", "press_desktop_key"
		if keys == nil {
			action, tool = "text", "type_desktop_text"
		}
		events = append(events, capture(id), Object{"tool": tool, "shortcut": keys, "ok": true, "input": Object{"action": action}, "state": "completed", "outcome": "acknowledged", "id": "input-" + id, "request_id": "request-" + id, "session_id": "same", "frame_id": id})
	}
	events = append(events, capture("last"))
	final := Object{"id": "last"}
	verify := func(events []Object) bool { return verifiedInteraction("edit-document", events, final) }
	if !verify(events) || !verifiedInteraction("open-window", events, final) {
		t.Fatal("complete order not recognized")
	}
	if verify(append(append([]Object{}, events[:8]...), events[10])) {
		t.Fatal("search alone passed")
	}
	if verifiedInteraction("open-window", []Object{events[0], events[1], events[10]}, final) {
		t.Fatal("no launch")
	}
	for _, tc := range []struct {
		index int
		key   string
		bad   any
	}{
		{1, "ok", false}, {3, "state", "failed"}, {5, "request_id", "request-1"}, {9, "outcome", "unknown"},
		{9, "session_id", "other"}, {9, "frame_id", "3"}, {7, "shortcut", []string{"Control_L", "s"}}, {9, "input", Object{"action": "click"}},
		{8, "replay_frame", ""}, {10, "frame", Object{"id": "old"}},
	} {
		e := events[tc.index]
		prior := e[tc.key]
		e[tc.key] = tc.bad
		if verify(events) {
			t.Error("accepted invalid", tc.index, tc.key)
		}
		e[tc.key] = prior
	}
}
