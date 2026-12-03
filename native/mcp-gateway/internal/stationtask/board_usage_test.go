//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestBoardUsageRetainsLegacyHistoryAndPerBoardWindows(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	for _, statement := range []string{
		`CREATE TABLE board_usage_history (serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE ON DELETE CASCADE,
			sampled_at REAL NOT NULL, document TEXT NOT NULL, PRIMARY KEY(serial,sampled_at))`,
		`INSERT INTO boards(serial,label,info) VALUES ('board-a','first','{}'),('board-b','second','{}')`,
		`INSERT INTO board_usage_history VALUES ('board-a',100,'{"sampled_at":100,"cpu":5}'),('board-a',120,'{"sampled_at":120,"cpu":6}'),
			('board-b',140,'{"sampled_at":140,"cpu":99}')`,
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, doc := range []string{`{"sampled_at":145,"cpu":10}`, `{"sampled_at":145,"cpu":11}`} {
		reply, err := boardUsage(ctx, conn, boardUsageRequest{Action: "record", Serial: "board-a", Sample: json.RawMessage(doc)})
		if err != nil || reply.Changed == nil || !*reply.Changed {
			t.Fatalf("setting sample: %+v %v", reply, err)
		}
	}
	if _, err := boardUsage(ctx, conn, boardUsageRequest{Action: "record", Serial: "not-a-board",
		Sample: json.RawMessage(`{"sampled_at":145,"cpu":11}`)}); err == nil {
		t.Fatal("unexpected record for unregistered board")
	}
	check := func(serial string, limit int, want ...string) {
		t.Helper()
		reply, err := boardUsage(ctx, conn, boardUsageRequest{Action: "list", Serial: serial, End: 200, Limit: limit})
		if err != nil || reply.Samples == nil {
			t.Fatalf("history: %+v %v", reply, err)
		}
		var got []string
		for _, document := range *reply.Samples {
			got = append(got, string(document))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("history for %s: got %q want %q", serial, got, want)
		}
	}
	check("board-a", 2, `{"sampled_at":120,"cpu":6}`, `{"sampled_at":145,"cpu":11}`)
	check("board-b", 2, `{"sampled_at":140,"cpu":99}`)
	cutoff := 120.0
	if _, err := boardUsage(ctx, conn, boardUsageRequest{Action: "prune", Cutoff: &cutoff}); err != nil {
		t.Fatal(err)
	}
	check("board-a", 10, `{"sampled_at":120,"cpu":6}`, `{"sampled_at":145,"cpu":11}`)
	check("board-b", 10, `{"sampled_at":140,"cpu":99}`)
}
