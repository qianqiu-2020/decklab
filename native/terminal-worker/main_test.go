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
