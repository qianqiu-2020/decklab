package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
)

func TestInterleavedTerminalOrderAndRetirement(t *testing.T) {
	var input bytes.Buffer
	encoder := json.NewEncoder(&input)
	const sessions = 32
	id := int64(0)
	for _, action := range []string{"create", "feed", "snapshot", "dispose"} {
		for i := range sessions {
			id++
			identity := fmt.Sprintf("fixture-%02d|", i)
			r := request{ID: id, SID: identity, Action: action, Kind: "ssh",
				Data: []byte(identity + "\r\n\x1b[6n"), Off: 17, Live: true,
				geometry: geometry{Cols: 80, Rows: 24}}
			if err := encoder.Encode(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	var output bytes.Buffer
	if err := serve(&input, &output); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	seen := make(map[int64]bool)
	idle := 0
	for {
		var reply response
		err := decoder.Decode(&reply)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if seen[reply.ID] || reply.Error != "" {
			t.Fatalf("unexpected reply ID %d, error %q", reply.ID, reply.Error)
		}
		seen[reply.ID] = true
		if reply.ID > 2*sessions && reply.ID <= 3*sessions {
			screen, ok := reply.Result["data"].(string)
			if !ok {
				t.Fatalf("snapshot missing for %d", reply.ID)
			}
			buffer, _ := base64.StdEncoding.DecodeString(screen)
			identity := fmt.Sprintf("fixture-%02d|", reply.ID-2*sessions-1)
			if !bytes.Contains(buffer, []byte(identity)) {
				t.Fatalf("snapshot %d did not preserve its own stream", reply.ID)
			}
		}
		if reply.Result["worker_idle"] == true {
			idle++
		}
	}
	if len(seen) != 4*sessions || idle != 1 {
		t.Fatalf("got %d responses and %d idle signals", len(seen), idle)
	}
}

func TestSnapshotPreservesBlankBackgroundAndWideWrap(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		prefix string
	}{
		{
			name:   "background gaps",
			input:  "\x1b[41m\x1b[2K\x1b[3GC\x1b[0m\x1b[13G界e\u0301",
			prefix: "\x1b[41m\x1b[2X\x1b[2CC\x1b[9X\x1b[9C\x1b[0m界e\u0301\x1b[41m\x1b[5X\r\n\x1b[0m\x1b[1A\x1b[15C",
		},
		{
			name:   "wide wrap",
			input:  "LLLLLLLLLLLLLLLLLLL界e\u0301",
			prefix: "LLLLLLLLLLLLLLLLLLL界e\u0301",
		},
	}
	for _, fixture := range cases {
		t.Run(fixture.name, func(t *testing.T) {
			terminal, err := newSession(request{Kind: "ssh", geometry: geometry{Cols: 20, Rows: 3}})
			if err != nil {
				t.Fatal(err)
			}
			defer terminal.term.Dispose()
			terminal.push([]byte(fixture.input), false)
			snapshot := observerSnapshot(terminal.term)
			screen, _, ok := bytes.Cut(snapshot, []byte("\x1b[?6l"))
			if !ok || !bytes.Equal(screen, []byte(fixture.prefix)) {
				t.Fatalf("screen bytes = %q, want %q", screen, fixture.prefix)
			}
		})
	}
}
