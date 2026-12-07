//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

type parallelAuditPeer struct {
	input   *io.PipeWriter
	output  *io.PipeReader
	replies <-chan registryReply
	stopped <-chan error
}

func startParallelAuditPeer(t *testing.T, ctx context.Context, board *boardRegistryHandlers,
	query func(context.Context, ReceiptQuery) ReceiptReply) parallelAuditPeer {
	t.Helper()
	requestReader, requestWriter := io.Pipe()
	replyReader, replyWriter := io.Pipe()
	if board.parallelAudit != nil {
		board.parallelAudit.guard.Interrupt = func() { _ = requestReader.Close() }
	}
	if query == nil {
		query = func(context.Context, ReceiptQuery) ReceiptReply { return ReceiptReply{Status: 200} }
	}
	replies := make(chan registryReply, maxParallelTerminalAudits+4)
	stopped := make(chan error, 1)
	go func() {
		stopped <- serveRegistryWithRuntime(ctx, requestReader, replyWriter, query, nil, nil, board, nil)
		close(stopped)
		_ = replyWriter.Close()
	}()
	go func() {
		defer close(replies)
		decoder := json.NewDecoder(replyReader)
		for {
			var reply registryReply
			if err := decoder.Decode(&reply); err != nil {
				return
			}
			replies <- reply
		}
	}()
	t.Cleanup(func() {
		_ = requestWriter.Close()
		_ = replyReader.Close()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Error("registry did not stop")
		}
	})
	return parallelAuditPeer{requestWriter, replyReader, replies, stopped}
}

func (peer parallelAuditPeer) record(t *testing.T, sequence uint64, operation, serial, ticket, actor string) {
	t.Helper()
	frame := struct {
		registryHeader
		terminalInputAuditRequest
	}{registryHeader{RegistryProtocolVersion, sequence, operation}, terminalInputAuditRequest{
		Action: "record", Serial: serial, AuditKey: ticket, SID: "serial", Actor: actor, Commands: []string{"echo " + actor},
	}}
	if err := json.NewEncoder(peer.input).Encode(frame); err != nil {
		t.Fatal(err)
	}
}

func (peer parallelAuditPeer) prepare(t *testing.T, sequence uint64, serial string) {
	t.Helper()
	frame := struct {
		registryHeader
		terminalInputAuditRequest
	}{registryHeader{RegistryProtocolVersion, sequence, terminalAuditPrepareOperation},
		terminalInputAuditRequest{Action: "prepare", Serial: serial}}
	if err := json.NewEncoder(peer.input).Encode(frame); err != nil {
		t.Fatal(err)
	}
}

func (peer parallelAuditPeer) expect(t *testing.T, sequence uint64, status int) registryReply {
	t.Helper()
	select {
	case reply, ok := <-peer.replies:
		if !ok || reply.Version != RegistryProtocolVersion || reply.Sequence != sequence || reply.Status != status {
			t.Fatalf("want reply %d with status %d: %+v", sequence, status, reply)
		}
		return reply
	case <-time.After(3 * time.Second):
		t.Fatalf("no reply %d", sequence)
		return registryReply{}
	}
}

func terminalAuditActors(t *testing.T, audit *terminalInputAudit, key string) string {
	t.Helper()
	db, err := audit.files.open(t.Context(), key, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var actors string
	if err := db.QueryRowContext(t.Context(), `SELECT coalesce(group_concat(actor, ','),'')
		FROM (SELECT actor FROM input_audit ORDER BY id)`).Scan(&actors); err != nil {
		t.Fatal(err)
	}
	return actors
}

func TestParallelRegistryAuditDurableOrderAndLegacyInterop(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ticketA := terminalAuditPrepare(t, audit, "BOARD-A")
	ticketB := terminalAuditPrepare(t, audit, "BOARD-B")
	keyA, _ := audit.checkTicket("BOARD-A", ticketA)
	keyB, _ := audit.checkTicket("BOARD-B", ticketB)
	newTicket := audit.ticket("BOARD-RENAMED", keyA)
	release := make(chan struct{})
	board := &boardRegistryHandlers{terminalAudit: audit.handle, parallelAudit: &parallelTerminalAudit{
		guard: TerminalAuditParallel{Confirm: func() error { return nil }}, writes: &audit.shardWrites,
		record: func(ctx context.Context, req terminalInputAuditRequest) (terminalShardWork, error) {
			job, err := audit.admitRecord(ctx, req)
			if err == nil && req.Actor == "first" {
				original := job.run
				job.run = func(ctx context.Context) (terminalInputAuditReply, error) {
					select {
					case <-release:
						return original(ctx)
					case <-ctx.Done():
						return terminalInputAuditReply{}, ctx.Err()
					}
				}
			}
			return job, err
		},
	}}
	peer := startParallelAuditPeer(t, ctx, board, func(ctx context.Context, _ ReceiptQuery) ReceiptReply {
		if _, err := audit.main.ExecContext(ctx, "UPDATE boards SET serial='BOARD-RENAMED' WHERE serial='BOARD-A'"); err != nil {
			return readFailure(503, "fixture rename failed")
		}
		return ReceiptReply{Status: 200}
	})
	defer cancel()
	peer.record(t, 1, terminalAuditRecordOperation, "BOARD-A", ticketA, "first")
	if _, err := io.WriteString(peer.input, "{\"version\":1,\"sequence\":2,\"operation\":\"query\"}\n"); err != nil {
		t.Fatal(err)
	}
	peer.expect(t, 2, 200)
	peer.record(t, 3, terminalAuditRecordOperation, "BOARD-RENAMED", newTicket, "second")
	peer.record(t, 4, terminalAuditRecordOperation, "BOARD-B", ticketB, "unrelated")
	if response := peer.expect(t, 4, 200); response.TerminalAudit == nil || terminalAuditActors(t, audit, keyB) != "unrelated" {
		t.Fatal("other board did not durably complete while first board was blocked")
	}
	if got := terminalAuditActors(t, audit, keyA); got != "" {
		t.Fatalf("queued board wrote before admission order allowed: %q", got)
	}
	peer.record(t, 5, "terminal-audit", "BOARD-RENAMED", newTicket, "legacy")
	_ = peer.input.Close() // Clean EOF drains, even before the first shard becomes writable.
	select {
	case reply := <-peer.replies:
		t.Fatalf("same board acknowledged before commit: %+v", reply)
	default:
	}
	close(release)
	for _, sequence := range []uint64{1, 3, 5} {
		if response := peer.expect(t, sequence, 200); response.TerminalAudit == nil {
			t.Fatal("missing audit acknowledgement")
		}
	}
	if got := terminalAuditActors(t, audit, keyA); got != "first,second,legacy" {
		t.Fatalf("unexpected durable audit order: %q", got)
	}
	select {
	case err := <-peer.stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("clean EOF failed to drain")
	}
}

func TestParallelRegistryAuditRejectsReplacedFileAndOldPeer(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	ticket := terminalAuditPrepare(t, audit, "BOARD-A")
	key, _ := audit.checkTicket("BOARD-A", ticket)
	legacy := startParallelAuditPeer(t, t.Context(), &boardRegistryHandlers{terminalAudit: audit.handle}, nil)
	legacy.record(t, 1, terminalAuditRecordOperation, "BOARD-A", ticket, "unnegotiated")
	legacy.expect(t, 1, 400)
	_ = legacy.input.Close()
	record := terminalInputAuditRequest{Action: "record", Serial: "BOARD-B", AuditKey: ticket,
		SID: "serial", Actor: "web"}
	if _, err := audit.admitRecord(t.Context(), record); !errors.Is(err, terminalAuditInvalid) {
		t.Fatalf("accepted ticket for different board: %v", err)
	}
	record.Serial = "BOARD-A"
	job, err := audit.admitRecord(t.Context(), record)
	if err != nil {
		t.Fatal(err)
	}
	path, err := audit.files.path(key)
	if err != nil {
		t.Fatal(err)
	}
	clone, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, clone, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := job.run(t.Context()); !errors.Is(err, terminalAuditUnavailable) {
		t.Fatalf("admitted record accepted replaced inode: %v", err)
	}
	if got := terminalAuditActors(t, audit, key); got != "" {
		t.Fatalf("replacement received audit: %q", got)
	}
}

func TestParallelAuditPrepareDoesNotBlockOtherBoardOrAcknowledgeReplacedFile(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	ticket := terminalAuditPrepare(t, audit, "BOARD-A")
	key, _ := audit.checkTicket("BOARD-A", ticket)
	release := make(chan struct{})
	board := &boardRegistryHandlers{parallelAudit: &parallelTerminalAudit{
		guard: TerminalAuditParallel{Confirm: func() error { return nil }}, writes: &audit.shardWrites,
		prepare: func(ctx context.Context, req terminalInputAuditRequest) (terminalShardWork, error) {
			job, err := audit.admitPrepare(ctx, req)
			if err == nil && req.Serial == "BOARD-A" {
				original := job.run
				job.run = func(ctx context.Context) (terminalInputAuditReply, error) {
					select {
					case <-release:
						return original(ctx)
					case <-ctx.Done():
						return terminalInputAuditReply{}, ctx.Err()
					}
				}
			}
			return job, err
		},
	}}
	peer := startParallelAuditPeer(t, t.Context(), board, nil)
	peer.prepare(t, 1, "BOARD-A")
	peer.prepare(t, 2, "BOARD-B")
	response := peer.expect(t, 2, 200)
	if response.TerminalAudit == nil {
		t.Fatal("other board did not receive an audit ticket")
	}
	if _, ok := audit.checkTicket("BOARD-B", response.TerminalAudit.AuditKey); !ok {
		t.Fatal("other board received the wrong ticket")
	}
	path, err := audit.files.path(key)
	if err != nil {
		t.Fatal(err)
	}
	clone, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, clone, 0o600); err != nil {
		t.Fatal(err)
	}
	close(release)
	if response := peer.expect(t, 1, 503); response.TerminalAudit != nil {
		t.Fatal("a replaced audit file received a ticket")
	}
}

func TestParallelRegistryAuditBoundsWritesAndStopsOnBrokenReply(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writes terminalShardWrites
	stop := make(chan struct{})
	entered := make(chan struct{})
	board := &boardRegistryHandlers{parallelAudit: &parallelTerminalAudit{
		guard: TerminalAuditParallel{Confirm: func() error { return nil }}, writes: &writes,
		record: func(context.Context, terminalInputAuditRequest) (terminalShardWork, error) {
			return terminalShardWork{key: "test-shard", run: func(ctx context.Context) (terminalInputAuditReply, error) {
				select {
				case <-entered:
				default:
					close(entered)
				}
				select {
				case <-stop:
					return terminalInputAuditReply{}, nil
				case <-ctx.Done():
					return terminalInputAuditReply{}, ctx.Err()
				}
			}}, nil
		},
	}}
	peer := startParallelAuditPeer(t, ctx, board, nil)
	defer cancel()
	for sequence := uint64(1); sequence <= maxParallelTerminalAudits+1; sequence++ {
		peer.record(t, sequence, terminalAuditRecordOperation, "BOARD-A", "fixture-ticket", "web")
	}
	peer.expect(t, maxParallelTerminalAudits+1, 429)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("did not start the first audit")
	}
	broken := errors.New("closed audit reply stream")
	_ = peer.output.CloseWithError(broken)
	close(stop)
	select {
	case err := <-peer.stopped:
		if !errors.Is(err, broken) || writes.previous("test-shard") != nil {
			t.Fatalf("returned without reporting failure and draining: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("failed reply did not interrupt waiting input")
	}
}

func TestParallelRegistryAuditDoesNotAcknowledgeAfterOwnerChanges(t *testing.T) {
	var writes terminalShardWrites
	committed := make(chan struct{})
	ownerChanged := errors.New("fixture registry owner changed after commit")
	board := &boardRegistryHandlers{parallelAudit: &parallelTerminalAudit{
		guard: TerminalAuditParallel{Confirm: func() error {
			select {
			case <-committed:
				return ownerChanged
			default:
				return nil
			}
		}}, writes: &writes,
		record: func(context.Context, terminalInputAuditRequest) (terminalShardWork, error) {
			return terminalShardWork{key: "test-shard", run: func(context.Context) (terminalInputAuditReply, error) {
				close(committed)
				return terminalInputAuditReply{}, nil
			}}, nil
		},
	}}
	peer := startParallelAuditPeer(t, t.Context(), board, nil)
	peer.record(t, 1, terminalAuditRecordOperation, "BOARD-A", "fixture-ticket", "web")
	select {
	case err := <-peer.stopped:
		if !errors.Is(err, ownerChanged) || writes.previous("test-shard") != nil {
			t.Fatalf("incorrect owner shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lost owner did not interrupt registry")
	}
	select {
	case reply, exists := <-peer.replies:
		if exists {
			t.Fatalf("lost owner acknowledged the input: %+v", reply)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reply stream closed late after owner loss")
	}
}
