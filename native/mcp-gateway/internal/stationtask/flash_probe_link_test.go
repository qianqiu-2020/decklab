//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
)

const (
	linkSerial     = "SN-EXAMPLE-1"
	linkOther      = "SN-EXAMPLE-2"
	linkPort       = "PORT_A"
	linkConnection = "0123456789abcdef01234567"
	linkLive       = "fedcba9876543210fedcba98"
)

// An unidentified USB attachment whose probe reads linkSerial and whose link
// nonce was echoed by exactly one unidentified console on linkPort.
func flashProbeLinkFixture(t *testing.T) (*sql.Conn, flashProbeRequest) {
	t.Helper()
	conn := boardIdentityFixture(t)
	for _, statement := range []string{
		"DROP TABLE flash_resource_holds",
		"CREATE TABLE flash_resource_holds(resource PRIMARY KEY,task_id,state,updated)",
		"CREATE TABLE tasks(id TEXT PRIMARY KEY,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)",
		stationdb.CommandStepsTable,
		"CREATE TABLE IF NOT EXISTS task_cancellations(task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, requested_at REAL NOT NULL)",
		"CREATE TABLE task_board_targets(task_id,serial,PRIMARY KEY(task_id,serial))",
		"CREATE TABLE flash_requests(actor,request_id,input_digest,task_id,PRIMARY KEY(actor,request_id))",
		"CREATE TABLE flash_details(task_id TEXT PRIMARY KEY,document TEXT,next_event INTEGER)",
		"CREATE TABLE flash_targets(id PRIMARY KEY,serial REFERENCES boards(serial),generation TEXT,document TEXT,seen REAL,present INTEGER)",
		"CREATE TABLE task_flash_targets(task_id,target_id,generation TEXT,PRIMARY KEY(task_id,target_id))",
	} {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	req := flashProbeRequest{Action: "accept", TaskID: strings.Repeat("a", 24), Actor: "web", ClientID: "page",
		TargetID: strings.Repeat("b", 24), Generation: strings.Repeat("c", 24)}
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO flash_targets VALUES(?,NULL,?,?,1,1)`, req.TargetID,
		req.Generation, `{"device":{"port_path":[1,2,3],"usb_address":7},"endpoint":"1.2.3"}`); err != nil {
		t.Fatal(err)
	}
	return conn, req
}

func linkDocument(state string) json.RawMessage {
	return json.RawMessage(`{"identity":{"serialno":"` + linkSerial + `","eeprom-serial":"` + linkSerial + `"},
		"mode":"loader","supported":false,"uart_link":{"connection_id":"` + linkConnection + `","by_path":"` + linkPort + `",
		"serial":"` + linkSerial + `","seen":1.5,"state":"` + state + `"}}`)
}

func liveConsoles(ids ...string) *[]string {
	return &ids
}

// runLinkProbe accepts, issues and finishes one unbound probe as the collector does.
func runLinkProbe(t *testing.T, conn *sql.Conn, req flashProbeRequest, finish flashProbeRequest) {
	t.Helper()
	ctx := t.Context()
	for _, action := range []string{"accept", "issue"} {
		step := req
		step.Action = action
		if _, err := flashProbeJournal(ctx, conn, step); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	finish.Action, finish.Cleanup = "finish", true
	if _, err := flashProbeJournal(ctx, conn, finish); err != nil {
		t.Fatalf("finish: %v", err)
	}
	var state, failure string
	if err := conn.QueryRowContext(ctx, "SELECT state,error FROM tasks WHERE id=?", req.TaskID).
		Scan(&state, &failure); err != nil || state != "completed" {
		t.Fatalf("probe did not complete: %q %q %v", state, failure, err)
	}
}

type storedLink struct {
	State        string  `json:"state"`
	Serial       string  `json:"serial"`
	ConnectionID string  `json:"connection_id"`
	ByPath       string  `json:"by_path"`
	Seen         float64 `json:"seen"`
	Reason       *string `json:"reason"`
}

func readStoredLink(t *testing.T, conn *sql.Conn, target string) (string, storedLink) {
	t.Helper()
	var serial sql.NullString
	var document string
	if err := conn.QueryRowContext(t.Context(), "SELECT serial,document FROM flash_targets WHERE id=?", target).
		Scan(&serial, &document); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Link storedLink `json:"uart_link"`
	}
	if err := json.Unmarshal([]byte(document), &stored); err != nil {
		t.Fatal(err)
	}
	return serial.String, stored.Link
}

func countRows(t *testing.T, conn *sql.Conn, query string, args ...any) int {
	t.Helper()
	var count int
	if err := conn.QueryRowContext(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func linkEventCount(t *testing.T, conn *sql.Conn) int {
	return countRows(t, conn, "SELECT count(*) FROM events WHERE action='identified-usb-link'")
}

// port_intervals exists only after the first identity write creates it.
func linkIntervals(t *testing.T, conn *sql.Conn) []portIntervalFixtureRow {
	t.Helper()
	if countRows(t, conn, "SELECT count(*) FROM sqlite_master WHERE name='port_intervals'") == 0 {
		return nil
	}
	return portIntervalRows(t, conn)
}

func TestFlashProbeBindsUniquePendingEchoInFinishTransaction(t *testing.T) {
	conn, req := flashProbeLinkFixture(t)
	finish := req
	finish.Document, finish.VerifiedSerial = linkDocument("pending-bind"), linkSerial
	finish.LiveConsoleIDs, finish.PortAlias = liveConsoles(), "A3"
	runLinkProbe(t, conn, req, finish)

	serial, link := readStoredLink(t, conn, req.TargetID)
	if serial != linkSerial || link.State != "linked" || link.Serial != linkSerial ||
		link.ConnectionID != linkConnection || link.ByPath != linkPort || link.Seen != 1.5 || link.Reason != nil {
		t.Fatalf("stored target = %q %+v", serial, link)
	}
	if countRows(t, conn, "SELECT count(*) FROM connection_identities WHERE connection_id=? AND serial=?",
		linkConnection, linkSerial) != 1 {
		t.Fatal("echoing console was not bound to the verified serial")
	}
	var actor, detail string
	if err := conn.QueryRowContext(t.Context(), `SELECT actor,detail FROM events
		WHERE serial=? AND action='identified-usb-link'`, linkSerial).Scan(&actor, &detail); err != nil ||
		actor != "service" || detail != linkPort {
		t.Fatalf("identification event = %q %q %v", actor, detail, err)
	}
	rows := linkIntervals(t, conn)
	if len(rows) != 1 || rows[0].Port != linkPort || rows[0].Alias != "A3" || rows[0].Serial != linkSerial ||
		rows[0].ConnectionID != linkConnection || rows[0].Source != "usb-link" || rows[0].To.Valid {
		t.Fatalf("port interval = %+v", rows)
	}
}

func TestFlashProbeEchoGuardsStoreBindFailedWithoutBinding(t *testing.T) {
	for _, guard := range []struct {
		name, reason string
		prepare      func(t *testing.T, conn *sql.Conn)
		live         *[]string
	}{
		{name: "connection owned by another board", reason: "该串口已属于另一块板卡",
			prepare: func(t *testing.T, conn *sql.Conn) {
				bindPortInterval(t, conn, linkOther, "PORT_B", "", linkConnection)
			}, live: liveConsoles()},
		{name: "board has another live bound console", reason: "该板已有另一个在线串口",
			prepare: func(t *testing.T, conn *sql.Conn) {
				bindPortInterval(t, conn, linkSerial, "PORT_B", "", linkLive)
			}, live: liveConsoles(linkLive, linkConnection)},
		{name: "older collector reported no live consoles", reason: "采集器未报告该板的在线串口",
			prepare: func(*testing.T, *sql.Conn) {}, live: nil},
		{name: "retired attachment", reason: "串口连接已变化",
			prepare: func(t *testing.T, conn *sql.Conn) {
				if _, err := conn.ExecContext(t.Context(), `INSERT INTO events(serial,ts,actor,action,detail)
					VALUES(NULL,1,'collector','serial-attachment-retired',?)`, linkConnection); err != nil {
					t.Fatal(err)
				}
			}, live: liveConsoles()},
	} {
		t.Run(guard.name, func(t *testing.T) {
			conn, req := flashProbeLinkFixture(t)
			guard.prepare(t, conn)
			before := linkIntervals(t, conn)
			bound := countRows(t, conn, "SELECT count(*) FROM connection_identities WHERE serial=?", linkSerial)
			finish := req
			finish.Document, finish.VerifiedSerial = linkDocument("pending-bind"), linkSerial
			finish.LiveConsoleIDs = guard.live
			runLinkProbe(t, conn, req, finish)

			serial, link := readStoredLink(t, conn, req.TargetID)
			if serial != linkSerial || link.State != "bind-failed" || link.Reason == nil ||
				!strings.Contains(*link.Reason, guard.reason) || link.ConnectionID != linkConnection ||
				link.ByPath != linkPort || link.Seen != 1.5 {
				t.Fatalf("stored target = %q %+v", serial, link)
			}
			if countRows(t, conn, "SELECT count(*) FROM connection_identities WHERE serial=?", linkSerial) != bound ||
				countRows(t, conn, "SELECT count(*) FROM connection_identities WHERE connection_id=? AND serial=?",
					linkConnection, linkSerial) != 0 {
				t.Fatal("a refused echo changed connection_identities")
			}
			if linkEventCount(t, conn) != 0 {
				t.Fatal("a refused echo recorded an identification event")
			}
			if after := linkIntervals(t, conn); len(after) != len(before) {
				t.Fatalf("a refused echo recorded a port interval: %+v", after)
			}
		})
	}
}

// boardFromFlashRead fails a conflicted probe first; bindProbeEcho keeps the
// same refusal so the guard does not depend on that ordering.
func TestFlashProbeEchoRefusesConflictedSerial(t *testing.T) {
	conn, req := flashProbeLinkFixture(t)
	ctx := t.Context()
	bindPortInterval(t, conn, linkSerial, "PORT_B", "", "")
	if _, err := conn.ExecContext(ctx, "INSERT INTO identity_conflicts VALUES(?,1)", linkSerial); err != nil {
		t.Fatal(err)
	}
	var observation map[string]json.RawMessage
	if err := json.Unmarshal(linkDocument("pending-bind"), &observation); err != nil {
		t.Fatal(err)
	}
	finish := req
	finish.LiveConsoleIDs = liveConsoles()
	if _, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return true, bindProbeEcho(ctx, tx, finish, linkSerial, observation, desktopJournalTime())
	}); err != nil {
		t.Fatal(err)
	}
	var link storedLink
	if err := json.Unmarshal(observation["uart_link"], &link); err != nil || link.State != "bind-failed" ||
		link.Reason == nil || !strings.Contains(*link.Reason, "身份冲突") {
		t.Fatalf("conflicted echo = %+v %v", link, err)
	}
	if countRows(t, conn, "SELECT count(*) FROM connection_identities WHERE connection_id=?", linkConnection) != 0 ||
		linkEventCount(t, conn) != 0 || len(linkIntervals(t, conn)) != 1 {
		t.Fatal("a conflicted echo was bound")
	}

	// The full probe still stops at the existing duplicate check without a document.
	finish.Document, finish.VerifiedSerial = linkDocument("pending-bind"), linkSerial
	for _, action := range []string{"accept", "issue"} {
		step := req
		step.Action = action
		if _, err := flashProbeJournal(ctx, conn, step); err != nil {
			t.Fatal(err)
		}
	}
	finish.Action, finish.Cleanup = "finish", true
	if _, err := flashProbeJournal(ctx, conn, finish); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := conn.QueryRowContext(ctx, "SELECT state FROM tasks WHERE id=?", req.TaskID).Scan(&state); err != nil ||
		state != "failed" {
		t.Fatalf("conflicted probe state = %q %v", state, err)
	}
	if serial, link := readStoredLink(t, conn, req.TargetID); serial != "" || link.State != "" {
		t.Fatalf("conflicted probe stored %q %+v", serial, link)
	}
}

func TestFlashProbeKeepsAmbiguousAndMismatchedEchoes(t *testing.T) {
	for _, state := range []string{"ambiguous", "mismatch"} {
		t.Run(state, func(t *testing.T) {
			conn, req := flashProbeLinkFixture(t)
			finish := req
			finish.Document, finish.VerifiedSerial = linkDocument(state), linkSerial
			finish.LiveConsoleIDs = liveConsoles()
			runLinkProbe(t, conn, req, finish)
			if _, link := readStoredLink(t, conn, req.TargetID); link.State != state || link.Reason != nil {
				t.Fatalf("stored link = %+v", link)
			}
			if countRows(t, conn, "SELECT count(*) FROM connection_identities") != 0 ||
				linkEventCount(t, conn) != 0 || len(linkIntervals(t, conn)) != 0 {
				t.Fatal("a non-unique echo was bound")
			}
		})
	}
}

func TestFlashProbeRepeatedEchoBindingIsIdempotent(t *testing.T) {
	conn, req := flashProbeLinkFixture(t)
	ctx := t.Context()
	finish := req
	finish.Document, finish.VerifiedSerial = linkDocument("pending-bind"), linkSerial
	finish.LiveConsoleIDs, finish.PortAlias = liveConsoles(), "A3"
	runLinkProbe(t, conn, req, finish)
	first := linkIntervals(t, conn)

	// A second finish of the completed task is stale and changes nothing.
	if _, err := flashProbeJournal(ctx, conn, finish); err == nil {
		t.Fatal("completed probe accepted a second finish")
	}
	// A later unbound observation of the same attachment echoes on the same
	// console, which the collector now lists as live for this serial.
	if _, err := conn.ExecContext(ctx, "UPDATE flash_targets SET serial=NULL WHERE id=?", req.TargetID); err != nil {
		t.Fatal(err)
	}
	again := req
	again.TaskID = strings.Repeat("d", 24)
	finish = again
	finish.Document, finish.VerifiedSerial = linkDocument("pending-bind"), linkSerial
	finish.LiveConsoleIDs, finish.PortAlias = liveConsoles(linkConnection), ""
	runLinkProbe(t, conn, again, finish)

	if _, link := readStoredLink(t, conn, req.TargetID); link.State != "linked" {
		t.Fatalf("repeated binding = %+v", link)
	}
	if countRows(t, conn, "SELECT count(*) FROM connection_identities WHERE connection_id=?", linkConnection) != 1 ||
		linkEventCount(t, conn) != 1 {
		t.Fatal("repeated binding wrote another identity row or event")
	}
	if rows := linkIntervals(t, conn); len(rows) != 1 || rows[0] != first[0] {
		t.Fatalf("repeated binding changed the interval: %+v / %+v", rows, first)
	}
}

func TestFlashProbeConsoleFactsAreStrictlyValidated(t *testing.T) {
	conn, req := flashProbeLinkFixture(t)
	ctx := t.Context()
	for _, action := range []string{"accept", "issue"} {
		step := req
		step.Action = action
		if _, err := flashProbeJournal(ctx, conn, step); err != nil {
			t.Fatal(err)
		}
	}
	tooMany := make([]string, maxLiveConsoleIDs+1)
	for index := range tooMany {
		tooMany[index] = strings.Repeat("0", 22) + string(rune('a'+index/10)) + string(rune('a'+index%10))
	}
	valid := req
	valid.Action, valid.Cleanup = "finish", true
	valid.Document, valid.VerifiedSerial = linkDocument("pending-bind"), linkSerial
	valid.LiveConsoleIDs = liveConsoles()
	for name, change := range map[string]func(*flashProbeRequest){
		"uppercase id":          func(r *flashProbeRequest) { r.LiveConsoleIDs = liveConsoles(strings.ToUpper(linkLive)) },
		"short id":              func(r *flashProbeRequest) { r.LiveConsoleIDs = liveConsoles("abc") },
		"duplicate id":          func(r *flashProbeRequest) { r.LiveConsoleIDs = liveConsoles(linkLive, linkLive) },
		"too many ids":          func(r *flashProbeRequest) { r.LiveConsoleIDs = &tooMany },
		"wide alias":            func(r *flashProbeRequest) { r.PortAlias = strings.Repeat("A", 33) },
		"padded alias":          func(r *flashProbeRequest) { r.PortAlias = " A3" },
		"facts without serial":  func(r *flashProbeRequest) { r.VerifiedSerial = "" },
		"facts on bound probe":  func(r *flashProbeRequest) { r.Serial = linkSerial },
		"facts on other action": func(r *flashProbeRequest) { r.Action = "issue" },
	} {
		invalid := valid
		change(&invalid)
		_, err := flashProbeJournal(ctx, conn, invalid)
		var failure *QueueFailure
		if !errors.As(err, &failure) || failure.Status != 400 {
			t.Fatalf("%s: expected 400, got %v", name, err)
		}
	}
	if _, link := readStoredLink(t, conn, req.TargetID); link.State != "" {
		t.Fatalf("an invalid request wrote the target: %+v", link)
	}
	if _, err := flashProbeJournal(ctx, conn, valid); err != nil {
		t.Fatal(err)
	}
}

// An older collector sends no live_console_ids. The registry frame still
// decodes, the probe completes, and the console stays unbound.
func TestFlashProbeOlderCollectorFrameNeverBinds(t *testing.T) {
	conn, req := flashProbeLinkFixture(t)
	ctx := t.Context()
	for _, action := range []string{"accept", "issue"} {
		step := req
		step.Action = action
		if _, err := flashProbeJournal(ctx, conn, step); err != nil {
			t.Fatal(err)
		}
	}
	frame := map[string]any{"version": 1, "sequence": 1, "operation": "flash-probe", "action": "finish",
		"task_id": req.TaskID, "actor": req.Actor, "client_id": req.ClientID, "target_id": req.TargetID,
		"generation": req.Generation, "serial": "", "cleanup": true, "verified_serial": linkSerial,
		"document": linkDocument("pending-bind")}
	wire, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := ServeBoardRegistry(ctx, bytes.NewReader(append(wire, '\n')), &output, conn); err != nil {
		t.Fatal(err)
	}
	var reply registryReply
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || reply.Status != 200 {
		t.Fatalf("older frame was refused: %s %v", &output, err)
	}
	if serial, link := readStoredLink(t, conn, req.TargetID); serial != linkSerial || link.State != "bind-failed" {
		t.Fatalf("older frame stored %q %+v", serial, link)
	}
	if countRows(t, conn, "SELECT count(*) FROM connection_identities") != 0 || len(linkIntervals(t, conn)) != 0 {
		t.Fatal("older frame bound the console")
	}

	// The current frame with the new fields decodes through the same strict reader.
	frame["sequence"], frame["live_console_ids"], frame["port_alias"] = 2, []string{}, "A3"
	if wire, err = json.Marshal(frame); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := ServeBoardRegistry(ctx, bytes.NewReader(append(wire, '\n')), &output, conn); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || reply.Status == 400 {
		t.Fatalf("current frame did not decode: %s %v", &output, err)
	}
}

func TestPortIntervalAcceptsUSBLinkSource(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	bindPortInterval(t, conn, linkSerial, linkPort, "", "")
	if _, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return true, recordPortInterval(ctx, tx, linkSerial, "PORT_B", "B1", linkConnection, "usb-link", desktopJournalTime())
	}); err != nil {
		t.Fatal(err)
	}
	rows := portIntervalRows(t, conn)
	if len(rows) != 2 || rows[1].Source != "usb-link" || rows[1].Port != "PORT_B" || !rows[0].To.Valid {
		t.Fatalf("usb-link interval = %+v", rows)
	}
	if _, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return true, recordPortInterval(ctx, tx, linkSerial, "PORT_C", "", "", "usb-guess", desktopJournalTime())
	}); err == nil {
		t.Fatal("unknown port interval source accepted")
	}
}

func TestFlashProbeRecoveryWithoutSerial(t *testing.T) {
	db, req := flashProbeLinkFixture(t)
	for _, action := range []string{"accept", "issue", "finish", "recover", "recover"} {
		req.Action = action
		switch action {
		case "finish":
			req.Error = "worker disconnected"
		case "recover":
			req.Attempt, req.Reason, req.Stopped = req.TaskID, "fixture stopped", true
		}
		if _, err := flashProbeJournal(t.Context(), db, req); err != nil {
			t.Fatal(action, err)
		}
	}
	var count int
	var reason string
	err := db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM flash_resource_holds) +
		(SELECT count(*) FROM boards) + (SELECT count(*) FROM events),
		json_extract(result,'$.recovery_confirmation.reason') FROM tasks WHERE id=?`, req.TaskID).Scan(&count, &reason)
	if err != nil || count != 0 || reason != req.Reason {
		t.Fatal("expected only the original task to record recovery", count, reason, err)
	}
}
