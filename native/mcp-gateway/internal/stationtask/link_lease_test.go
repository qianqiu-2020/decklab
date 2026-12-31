//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationlease"
)

func linkLeaseFixture(t *testing.T) (*LocalRegistry, LinkLease) {
	t.Helper()
	r := localRegistryFixture(t, false)
	if _, err := r.conn.ExecContext(t.Context(), "INSERT INTO connection_identities VALUES(?,'board-a',1),(?,'board-b',1)", linkConnection, linkLive); err != nil {
		t.Fatal(err)
	}
	return r, LinkLease{ID: strings.Repeat("1", 24), Actor: "web", ClientID: "page", Serial: "board-a", ConnectionID: linkConnection,
		Channel: "jtag", Resource: "probe-1", Mode: "exclusive", BoardPolicy: "respect", Generation: "generation-1", Expires: desktopJournalTime() + 60}
}

func requireLinkOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestLinkLeasePhysicalResourceAndAliases(t *testing.T) {
	ctx := t.Context()
	r, l := linkLeaseFixture(t)
	requireLinkOK(t, r.AcquireLink(ctx, l))
	alias := l
	alias.ID, alias.Channel, alias.Serial, alias.ConnectionID = strings.Repeat("2", 24), "debug", "board-b", linkLive
	checkDesktopFailure(t, r.CheckLinkAvailable(ctx, alias), 423)
	checkDesktopFailure(t, r.AcquireLink(ctx, alias), 423)
	alias.Resource = "probe-2"
	alias.Conflicts = []string{"jtag"}
	checkDesktopFailure(t, r.AcquireLink(ctx, alias), 423)
	alias.Conflicts = nil
	requireLinkOK(t, r.AcquireLink(ctx, alias))
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	checkDesktopFailure(t, r.AcquireLink(ctx, l), 409)
	l.ID, l.Conflicts = strings.Repeat("3", 24), []string{"debug"}
	checkDesktopFailure(t, r.AcquireLink(ctx, l), 423)
	requireLinkOK(t, r.ReleaseLink(ctx, alias.ID))

	l.Mode, l.Conflicts = "shared", nil
	requireLinkOK(t, r.AcquireLink(ctx, l))
	alias = l
	alias.ID, alias.Channel = strings.Repeat("4", 24), "debug"
	for _, change := range []func(*LinkLease){
		func(b *LinkLease) { b.Serial, b.ConnectionID = "board-b", linkLive },
		func(b *LinkLease) { b.ConnectionID = "" },
		func(b *LinkLease) { b.Generation = "generation-2" },
		func(b *LinkLease) { b.Mode = "exclusive" },
	} {
		bad := alias
		change(&bad)
		checkDesktopFailure(t, r.AcquireLink(ctx, bad), 423)
	}
	requireLinkOK(t, r.AcquireLink(ctx, alias))
	requireLinkOK(t, r.FenceLink(ctx, alias.ID))
	checkDesktopFailure(t, r.RenewLink(ctx, alias.ID, l.Expires), 409)
	requireLinkOK(t, r.CheckLink(ctx, l.ID))
	extra := l
	extra.ID = strings.Repeat("5", 24)
	checkDesktopFailure(t, r.AcquireLink(ctx, extra), 423)
	requireLinkOK(t, r.ReleaseLink(ctx, alias.ID))
	requireLinkOK(t, r.AcquireLink(ctx, extra))
}

func TestLinkLeaseConcurrentExclusive(t *testing.T) {
	ctx := t.Context()
	r, l := linkLeaseFixture(t)
	attempts := make(chan error, 2)
	for _, id := range []string{"a", "b"} {
		go func(q LinkLease) { q.ID = strings.Repeat(id, 24); attempts <- r.AcquireLink(ctx, q) }(l)
	}
	first, second := <-attempts, <-attempts
	if first != nil {
		first, second = second, first
	}
	requireLinkOK(t, first)
	checkDesktopFailure(t, second, 423)
}

func TestLinkLeaseBoardAndChannelFences(t *testing.T) {
	r, l := linkLeaseFixture(t)
	ctx := t.Context()
	q := LeaseRequest{Action: "claim", Serial: l.Serial, ConnectionID: l.ConnectionID, Actor: l.Actor, ClientID: l.ClientID, TTL: 60}
	q.Channel = l.Channel
	_, err := r.Lease(ctx, q)
	checkDesktopFailure(t, err, 400)
	q.Channel = ""
	l.Conflicts = []string{"serial", "adb", "desktop"}
	requireLinkOK(t, r.AcquireLink(ctx, l))
	_, err = r.Lease(ctx, q)
	checkDesktopFailure(t, err, 423)
	checkDesktopFailure(t, r.CheckLinkConflicts(ctx, l.Serial, "adb", "ssh"), 423)
	requireLinkOK(t, r.CheckLinkConflicts(ctx, l.Serial, "ssh"))
	requireLinkOK(t, r.CheckLinkConflicts(ctx, "board-b", "adb"))
	_, err = r.Switch(ctx, SwitchRequest{Action: "check", Serial: l.Serial, Connection: l.ConnectionID, Pending: strings.Repeat("3", 24), Path: "fixture"})
	checkDesktopFailure(t, err, 423)
	for _, channel := range []string{"serial", "adb"} {
		q.Channel = channel
		_, err = r.Lease(ctx, q)
		checkDesktopFailure(t, err, 423)
	}
	input := LeaseRequest{Action: "remote-input", Actor: l.Actor, ClientID: l.ClientID, Serial: l.Serial, ConnectionID: l.ConnectionID, RemoteChannel: "desktop"}
	_, err = r.Lease(ctx, input)
	checkDesktopFailure(t, err, 423)
	input.RemoteChannel = "ssh"
	_, err = r.Lease(ctx, input)
	requireLinkOK(t, err)
	q.Channel = "ssh"
	claim, err := r.Lease(ctx, q)
	requireLinkOK(t, err)
	same := l
	same.ID, same.Resource, same.Conflicts = strings.Repeat("4", 24), "probe-2", []string{"ssh"}
	checkDesktopFailure(t, r.AcquireLink(ctx, same), 423)
	q.Action, q.Proof = "release", claim.ExecutionLease
	_, err = r.Lease(ctx, q)
	requireLinkOK(t, err)
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	q.Action, q.Channel, q.Proof = "claim", "", nil
	claim, err = r.Lease(ctx, q)
	requireLinkOK(t, err)
	checkDesktopFailure(t, r.AcquireLink(ctx, same), 423)
	same.BoardPolicy = "independent"
	requireLinkOK(t, r.AcquireLink(ctx, same))
	q.Action, q.Proof = "release", claim.ExecutionLease
	_, err = r.Lease(ctx, q)
	requireLinkOK(t, err)
	q.Action, q.Actor, q.Proof = "claim", "fleet/fixture/allocation", nil
	q.FleetClaim = &stationlease.Allocation{ID: strings.Repeat("b", 32), Token: strings.Repeat("t", 43), ExpiresBefore: int64(desktopJournalTime()) + 45}
	_, err = r.Lease(ctx, q)
	checkDesktopFailure(t, err, 423)
	requireLinkOK(t, r.ReleaseLink(ctx, same.ID))
	_, err = r.Lease(ctx, q)
	requireLinkOK(t, err)
	same.ID = strings.Repeat("5", 24)
	checkDesktopFailure(t, r.AcquireLink(ctx, same), 423)
}

func TestLinkLeasePortIdentityAndPreciseConflicts(t *testing.T) {
	r, l := linkLeaseFixture(t)
	ctx := t.Context()
	port := PortTarget{Path: "fixture", ID: strings.Repeat("d", 24)}
	l.Serial, l.ConnectionID = PortControlPrefix+port.ID, strings.Repeat("e", 24)
	l.BoardPolicy, l.Conflicts = "independent", []string{"control"}
	checkDesktopFailure(t, r.CheckLinkAvailable(ctx, l), 409)
	_, err := r.conn.ExecContext(ctx, "INSERT INTO managed_ports VALUES(?,?,?)", port.Path, port.ID, l.ConnectionID)
	requireLinkOK(t, err)
	serial := l
	serial.ID, serial.Conflicts = strings.Repeat("4", 24), []string{"serial"}
	requireLinkOK(t, r.AcquireLink(ctx, serial))
	input := LeaseRequest{Action: "serial-access", Actor: "service", ConnectionID: l.ConnectionID}
	_, err = r.Lease(ctx, input)
	checkDesktopFailure(t, err, 423)
	requireLinkOK(t, r.ReleaseLink(ctx, serial.ID))
	requireLinkOK(t, r.AcquireLink(ctx, l))
	for _, mode := range []string{"next", "board"} {
		_, err = r.Switch(ctx, SwitchRequest{Action: "check", Mode: mode, Path: port.Path, PortID: port.ID, Connection: l.ConnectionID, Pending: linkLive})
		checkDesktopFailure(t, err, 423)
	}
	_, err = r.Lease(ctx, input)
	requireLinkOK(t, err)
	q := Admission{Kind: "hardware-reset", Port: &port, desktopAdmission: desktopAdmission{Actor: l.Actor, ClientID: l.ClientID, ConnectionID: l.ConnectionID, Limit: 4, RequestID: "port-task-fixture", InputDigest: strings.Repeat("b", 64)}}
	_, err = r.Admit(ctx, q)
	checkDesktopFailure(t, err, 423)
	q.Kind = serialBoardTask
	job, err := r.Admit(ctx, q)
	requireLinkOK(t, err)
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	l.ID = strings.Repeat("3", 24)
	l.Conflicts = []string{"serial"}
	err = r.AcquireLink(ctx, l)
	checkDesktopFailure(t, err, 423)
	if BlockingTask(err) != job.TaskID {
		t.Fatal("missing blocking task", err)
	}
	l.Conflicts = []string{"control"}
	requireLinkOK(t, r.AcquireLink(ctx, l))
	_, err = r.OpenPort(ctx, port.Path, strings.Repeat("f", 24))
	requireLinkOK(t, err)
	held, err := r.LinkLeases(ctx)
	if err != nil || len(held) != 1 || held[0].State != "recovery" {
		t.Fatal("old port generation not fenced", held, err)
	}
	checkDesktopFailure(t, r.CheckLink(ctx, l.ID), 409)
	checkDesktopFailure(t, r.CheckLinkAvailable(ctx, l), 409)
	var count int
	requireLinkOK(t, r.conn.QueryRowContext(ctx, "SELECT count(*) FROM boards WHERE serial LIKE '@port:%'").Scan(&count))
	if count != 0 {
		t.Fatal("registered a synthetic board")
	}
}

func TestLinkLeaseRecovery(t *testing.T) {
	for _, event := range []string{"restart", "revoke", "expire", "reconnect"} {
		t.Run(event, func(t *testing.T) {
			r, l := linkLeaseFixture(t)
			ctx := t.Context()
			l.Actor = "shared-agent/0123456789abcdef"
			requireLinkOK(t, r.AcquireLink(ctx, l))
			requireLinkOK(t, r.RenewLink(ctx, l.ID, l.Expires+10))
			switch event {
			case "restart":
				_, err := r.conn.ExecContext(ctx, "INSERT INTO link_requests(caller,request_id,digest,state,created,updated,receipt) VALUES('fixture','r','d','running',0,0,'{}')")
				requireLinkOK(t, err)
				_, err = recoverStationTasks(ctx, r.conn, true, nil)
				requireLinkOK(t, err)
				var state string
				requireLinkOK(t, r.conn.QueryRowContext(ctx, "SELECT state FROM link_requests WHERE request_id='r'").Scan(&state))
				if state != "unknown" {
					t.Fatal("unconfirmed outcome lost:", state)
				}
			case "revoke":
				stopped, err := r.StopActor(ctx, l.Actor)
				requireLinkOK(t, err)
				if stopped {
					t.Fatal("reported stopped before handle closed")
				}
			case "expire":
				_, err := r.conn.ExecContext(ctx, "UPDATE link_leases SET expires=0")
				requireLinkOK(t, err)
			case "reconnect":
				connection := strings.Repeat("f", 24)
				requireLinkOK(t, r.linkTransaction(ctx, "test-reconnect", func(ctx context.Context, tx *sql.Tx, now float64) error {
					return bindBoardConnection(ctx, tx, l.Serial, &connection, now)
				}))
				held, err := r.LinkLeases(ctx)
				if err != nil || len(held) != 1 || held[0].State != "recovery" {
					t.Fatal("old board generation not fenced", held, err)
				}
			}
			checkDesktopFailure(t, r.CheckLink(ctx, l.ID), 409)
			checkDesktopFailure(t, r.RenewLink(ctx, l.ID, l.Expires+20), 409)
			leases, err := r.LinkLeases(ctx)
			requireLinkOK(t, err)
			if len(leases) != 1 || leases[0].State != "recovery" {
				t.Fatal(leases)
			}
			next := l
			next.ID, next.Serial, next.ConnectionID = strings.Repeat("6", 24), "board-b", linkLive
			checkDesktopFailure(t, r.AcquireLink(ctx, next), 423)
			requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
			requireLinkOK(t, r.AcquireLink(ctx, next))
			requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
			requireLinkOK(t, r.CheckLink(ctx, next.ID))
		})
	}
}

func TestLinkLeaseTransferBothDirections(t *testing.T) {
	r, l := linkLeaseFixture(t)
	ctx := t.Context()
	q := transferAdmission{Kind: "file-copy", Actor: l.Actor, ClientID: l.ClientID, Limit: 4, Channels: []string{"ssh", "adb"},
		Targets: []transferTarget{{l.Serial, l.ConnectionID}, {"board-b", linkLive}}}
	l.BoardPolicy = "independent"
	l.Conflicts = []string{"ssh"}
	requireLinkOK(t, r.AcquireLink(ctx, l))
	_, err := acceptTransfer(ctx, r.conn, q)
	checkDesktopFailure(t, err, 423)
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	l.Serial, l.ConnectionID, l.ID = "board-b", linkLive, strings.Repeat("2", 24)
	requireLinkOK(t, r.AcquireLink(ctx, l))
	admitted, err := acceptTransfer(ctx, r.conn, q)
	requireLinkOK(t, err)
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	requireLinkOK(t, r.CheckLinkAvailable(ctx, l))
	l.Conflicts = []string{"adb"}
	checkDesktopFailure(t, r.CheckLinkAvailable(ctx, l), 423)
	l.Serial, l.ConnectionID = "board-a", linkConnection
	requireLinkOK(t, r.CheckLinkAvailable(ctx, l))
	l.Conflicts = []string{"ssh"}
	checkDesktopFailure(t, r.CheckLinkAvailable(ctx, l), 423)
	claimed, err := r.Queue(ctx, QueueRequest{TaskID: admitted.TaskID, Operation: "claim", TracksOutcome: true})
	if err != nil || !claimed {
		t.Fatal("claim", err)
	}
	issued, err := changeTransfer(ctx, r.conn, transferTransition{desktopTransition: desktopTransition{TaskID: admitted.TaskID, Event: "issue"}})
	if err != nil || !issued {
		t.Fatal("issue", err)
	}
}

func TestLinkLeaseControlAndFlash(t *testing.T) {
	r, l := linkLeaseFixture(t)
	ctx := t.Context()
	req := flashProbeRequest{Action: "accept", TaskID: strings.Repeat("a", 24), Actor: l.Actor, ClientID: l.ClientID,
		TargetID: strings.Repeat("b", 24), Generation: strings.Repeat("c", 24), Serial: l.Serial}
	_, err := r.conn.ExecContext(ctx, `INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,?,?,?,1,1)`, req.TargetID,
		req.Serial, req.Generation, `{"device":{"port_path":[1,2,3],"usb_address":7},"endpoint":"1.2.3"}`)
	requireLinkOK(t, err)
	requireLinkOK(t, r.AcquireLink(ctx, l))
	_, err = flashProbeJournal(ctx, r.conn, req)
	checkDesktopFailure(t, err, 423)
	q := Admission{Kind: "hardware-reset", desktopAdmission: desktopAdmission{Actor: l.Actor, ClientID: l.ClientID, Serial: l.Serial, ConnectionID: l.ConnectionID, Limit: 4, RequestID: "reset-task-fixture", InputDigest: strings.Repeat("b", 64)}}
	_, err = r.Admit(ctx, q)
	checkDesktopFailure(t, err, 423)
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	_, err = flashProbeJournal(ctx, r.conn, req)
	requireLinkOK(t, err)
	checkDesktopFailure(t, r.CheckLinkAvailable(ctx, l), 423)
	l.BoardPolicy = "independent"
	l.Conflicts = []string{"control"}
	requireLinkOK(t, r.CheckLinkAvailable(ctx, l))
	l.Conflicts = []string{"flash"}
	checkDesktopFailure(t, r.CheckLinkAvailable(ctx, l), 423)
}

func TestLinkLeaseIndependentStillProtectsDeclaredCommand(t *testing.T) {
	r, l := linkLeaseFixture(t)
	ctx := t.Context()
	l.BoardPolicy, l.Conflicts = "independent", []string{"adb"}
	q := LeaseRequest{Action: "claim", Serial: l.Serial, ConnectionID: l.ConnectionID, Actor: l.Actor, ClientID: l.ClientID, TTL: 60}
	claim, err := r.Lease(ctx, q)
	requireLinkOK(t, err)
	requireLinkOK(t, r.AcquireLink(ctx, l))
	job := Admission{Kind: adbBoardTask, USBPort: "1-2.3", Proof: claim.ExecutionLease,
		desktopAdmission: desktopAdmission{Actor: l.Actor, ClientID: l.ClientID, Serial: l.Serial, ConnectionID: l.ConnectionID,
			RequestID: "adb-task-fixture", InputDigest: strings.Repeat("b", 64), Limit: 4}}
	_, err = r.Admit(ctx, job)
	checkDesktopFailure(t, err, 423)
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	accepted, err := r.Admit(ctx, job)
	requireLinkOK(t, err)
	err = r.CheckLinkAvailable(ctx, l)
	checkDesktopFailure(t, err, 423)
	if BlockingTask(err) != accepted.TaskID {
		t.Fatal("missing blocking task", err)
	}
	l.Conflicts = []string{"serial"}
	requireLinkOK(t, r.CheckLinkAvailable(ctx, l))
}

func TestLinkLeaseStandaloneAndInvalidSession(t *testing.T) {
	r, l := linkLeaseFixture(t)
	ctx := t.Context()
	l.Serial, l.ConnectionID, l.BoardPolicy = "", "", "independent"
	for _, change := range []func(*LinkLease){
		func(b *LinkLease) { b.ConnectionID = linkConnection },
		func(b *LinkLease) { b.Channel = "serial" },
		func(b *LinkLease) { b.Mode = "" },
		func(b *LinkLease) { b.Resource = "invalid path" },
		func(b *LinkLease) { b.Generation = "" },
		func(b *LinkLease) { b.Actor = "" },
		func(b *LinkLease) { b.Expires = 0 },
	} {
		bad := l
		change(&bad)
		checkDesktopFailure(t, r.AcquireLink(ctx, bad), 400)
	}
	requireLinkOK(t, r.AcquireLink(ctx, l))
	if idle, err := IdleForRemoval(ctx, r.conn); err != nil || idle {
		t.Fatal("live standalone link reported idle", idle, err)
	}
	requireLinkOK(t, r.ReleaseLink(ctx, l.ID))
	if idle, err := IdleForRemoval(ctx, r.conn); err != nil || !idle {
		t.Fatal("released standalone link blocked removal", idle, err)
	}
}

func TestLinkLeaseRemovalBeforeFirstStart(t *testing.T) {
	r, l := linkLeaseFixture(t)
	ctx := t.Context()
	_, err := r.conn.ExecContext(ctx, "DROP TABLE link_leases")
	requireLinkOK(t, err)
	if idle, err := IdleForRemoval(ctx, r.conn); err == nil || idle {
		t.Fatal("accepted a partial registry", idle, err)
	}
	_, err = r.conn.ExecContext(ctx, "DROP TABLE link_bindings; DROP TABLE link_requests")
	requireLinkOK(t, err)
	if idle, err := IdleForRemoval(ctx, r.conn); err != nil || !idle {
		t.Fatal("pre-extension registry reported busy", idle, err)
	}
	_, err = r.conn.ExecContext(ctx, "INSERT INTO board_input_owners VALUES (?,?,?, '',2,'h','recovery',1,1)", l.Serial, l.ID, l.Actor)
	requireLinkOK(t, err)
	if idle, err := IdleForRemoval(ctx, r.conn); err != nil || idle {
		t.Fatal("legacy lease missing from removal check", idle, err)
	}
}
