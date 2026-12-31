//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationdb"
)

// LocalRegistry gives the collector typed access to the very same transactions
// as the inherited protocol. The pinned single writer is never replaced after
// an indeterminate failure. Serial reads do not enter this critical section.
type LocalRegistry struct {
	audit      *terminalInputAudit
	key        [32]byte
	hasKey     bool
	base       string
	conn       *sql.Conn
	token      chan struct{}
	readers    *sql.DB
	readMu     sync.RWMutex
	history    chan struct{}
	auditSlots chan struct{}
	auditJobs  sync.WaitGroup
	timings    registryTimings
	dead       atomic.Pointer[string]
	slow       atomic.Int64
}
type DirectoryRequest = boardDirectoryRequest
type DirectoryReply = boardDirectoryReply
type BoardRecord = boardRegistryRecord
type IdentifyAttachment = uartIdentifyAttachment
type IdentityAssociation = uartAssociationRequest
type ConflictResolution = boardConflictResolution
type IdentityRequest = boardIdentityRequest
type ArchiveAlias = boardArchiveAlias
type IdentityReply = boardIdentityReply
type LeaseRequest = boardLeaseRequest
type LeaseReply = boardLeaseReply
type LeaseOwner = boardLeasePublic
type TerminalRequest = terminalJournalRequest
type TerminalReply = terminalJournalReply
type CaptureRecord = terminalCaptureRecord
type CaptureDetail = terminalCaptureDetail

func (r *LocalRegistry) Terminal(ctx context.Context, q TerminalRequest) (TerminalReply, error) {
	if q.Action == "history" || q.Action == "capture" {
		return readLocal(ctx, r, "terminal-history", func(ctx context.Context, db journalReader) (TerminalReply, error) {
			return terminalHistory(ctx, db, q)
		})
	}
	read := q.Action == "login-metadata" || q.Action == "identified"
	return useLocalOp(ctx, r, !read, "terminal", func(ctx context.Context, c *sql.Conn) (TerminalReply, error) { return terminalJournal(ctx, c, q) })
}
func AllowCommand(command string) bool { return reusableTerminalCommand(command) }

type AuditRequest = terminalInputAuditRequest
type AuditReply = terminalInputAuditReply

func (r *LocalRegistry) Audit(ctx context.Context, q AuditRequest) (AuditReply, error) {
	if q.Action == "commands" {
		return readLocal(ctx, r, "command-history", func(ctx context.Context, db journalReader) (AuditReply, error) {
			return r.audit.commandReply(ctx, db, q)
		})
	}
	op := "input-record"
	if q.Action == "prepare" {
		op = "input-prepare"
	}
	if !r.Lost() && r.audit.writeShards && (q.Action == "prepare" || q.Action == "record" && q.AuditKey != "") {
		return r.auditFile(ctx, op, q)
	}
	return useLocalOp(ctx, r, true, op, func(ctx context.Context, _ *sql.Conn) (AuditReply, error) {
		return r.audit.handle(ctx, q)
	})
}

var ErrRegistryLost = errors.New("station registry unavailable")

// A nonempty handoff only defers fencing candidate owners until the first
// scan. The collector must finish that scan before serving any requests.
func ConnectLocal(ctx context.Context, db *sql.DB, base string, perBoard bool, handoff map[string]bool) (*LocalRegistry, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if err = VerifyRegistry(ctx, conn); err == nil {
		_, err = recoverStationTasks(ctx, conn, true, handoff)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	readers, err := stationdb.OpenRegistryReaders(ctx, conn)
	if err == nil {
		var reader *sql.Conn
		if reader, err = readers.Conn(ctx); err == nil {
			err = VerifyRegistry(ctx, reader)
			reader.Close()
		}
	}
	if err != nil {
		if readers != nil {
			readers.Close()
		}
		conn.Close()
		return nil, err
	}
	return &LocalRegistry{conn: conn, base: base, audit: newTerminalInputAudit(conn, base, perBoard),
		token: make(chan struct{}, 1), readers: readers, history: make(chan struct{}, 2),
		auditSlots: make(chan struct{}, maxParallelTerminalAudits)}, nil
}

func (r *LocalRegistry) FinishHandoff(ctx context.Context, attached map[string]bool) error {
	_, err := useLocalOp(ctx, r, true, "handoff", func(ctx context.Context, c *sql.Conn) (int, error) {
		return boardTransaction(ctx, c, func(tx *sql.Tx) (int, error) {
			return 0, fenceRestartLeases(ctx, tx, desktopJournalTime(), attached)
		})
	})
	return err
}

func (r *LocalRegistry) Close() error {
	if r == nil {
		return nil
	}
	r.markLost("closed")
	r.token <- struct{}{}
	defer func() { <-r.token }()
	r.readMu.Lock()
	defer r.readMu.Unlock()
	r.auditJobs.Wait()
	r.audit.close()
	return errors.Join(r.readers.Close(), r.conn.Close())
}

// Fence stops further admission after a durable task could not be settled.
// Only a new owner running RecoverStation may resume service.
func (r *LocalRegistry) Fence()                 { r.markLost("unsettled operation") }
func (r *LocalRegistry) markLost(reason string) { r.dead.CompareAndSwap(nil, &reason) }
func (r *LocalRegistry) Lost() bool             { return r == nil || r.dead.Load() != nil }

// Failure is for the collector's exit log only. Keep the first cause, never
// the underlying driver message, arguments or request. Clients get ErrRegistryLost.
func (r *LocalRegistry) Failure() error {
	if r == nil {
		return ErrRegistryLost
	}
	if reason := r.dead.Load(); reason != nil {
		return fmt.Errorf("%w (%s)", ErrRegistryLost, *reason)
	}
	return nil
}

func (r *LocalRegistry) Degraded() bool {
	if r == nil {
		return true
	}
	since := r.slow.Load()
	return r.Lost() || since != 0 && time.Now().UnixMilli()-since >= 2000
}

func useLocal[T any](ctx context.Context, r *LocalRegistry, write bool, run func(context.Context, *sql.Conn) (T, error)) (result T, err error) {
	return useLocalOp(ctx, r, write, "registry", run)
}

func useLocalOp[T any](ctx context.Context, r *LocalRegistry, write bool, op string, run func(context.Context, *sql.Conn) (T, error)) (result T, err error) {
	if r.Lost() {
		return result, ErrRegistryLost
	}
	if write && r.Degraded() {
		return result, ErrRegistryLost
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started, acquired := time.Now(), time.Time{}
	defer func() { r.timings.record(op, started, acquired, err) }()
	select {
	case r.token <- struct{}{}:
		acquired = time.Now()
	case <-ctx.Done():
		return result, ctx.Err()
	}
	defer func() { r.slow.Store(0); <-r.token }()
	if r.Lost() {
		return result, ErrRegistryLost
	}
	if e := ctx.Err(); e != nil {
		return result, e
	}
	r.slow.Store(time.Now().UnixMilli())
	if write {
		// A disconnected HTTP client cannot cancel a dispatched transaction.
		// Bound its remaining duration independently and keep the committed receipt.
		deadline, _ := ctx.Deadline()
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(context.WithoutCancel(ctx), deadline)
		defer stop()
	}
	result, err = run(ctx, r.conn)
	var cause string
	switch {
	case errors.Is(err, sql.ErrConnDone), errors.Is(err, driver.ErrBadConn):
		cause = "connection"
	case errors.Is(err, ErrJournalConnection):
		cause = "transaction"
	case write && ctx.Err() != nil && err != nil:
		cause = "write-timeout"
	default:
		return result, err
	}
	r.markLost(fmt.Sprintf("cause=%s op=%s queue_ms=%d work_ms=%d", cause, op,
		acquired.Sub(started).Milliseconds(), time.Since(acquired).Milliseconds()))
	return result, ErrRegistryLost
}

func (r *LocalRegistry) Directory(ctx context.Context, q DirectoryRequest) (DirectoryReply, error) {
	return useLocalOp(ctx, r, false, "directory", func(ctx context.Context, c *sql.Conn) (DirectoryReply, error) { return readBoardDirectory(ctx, c, q) })
}
func (r *LocalRegistry) Bind(ctx context.Context, q IdentityRequest, valid func() bool) (IdentityReply, error) {
	return r.BindAndPublish(ctx, q, valid, nil)
}

// BindAndPublish publishes a committed board before the next Receipt can
// observe the completed identification. The callback holds the registry
// token and must only update memory, without I/O or reentering the registry.
func (r *LocalRegistry) BindAndPublish(ctx context.Context, q IdentityRequest, valid func() bool, publish func(*BoardRecord) error) (IdentityReply, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (IdentityReply, error) {
		reply, err := mutateObservedIdentity(ctx, c, q, valid)
		if err == nil && publish != nil {
			err = publish(reply.Board)
		}
		return reply, err
	})
}
func (r *LocalRegistry) Identity(ctx context.Context, q IdentityRequest) (IdentityReply, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (IdentityReply, error) { return mutateBoardIdentity(ctx, c, q) })
}
func (r *LocalRegistry) Lease(ctx context.Context, q LeaseRequest) (LeaseReply, error) {
	mutation := q.Action != "status" && q.Action != "serial-access" && q.Action != "remote-input" && q.Action != "check"
	op := "lease"
	if q.Action == "serial-access" || q.Action == "serial-write-access" || q.Action == "remote-input" || q.Action == "check" {
		op = "input-check"
	}
	return useLocalOp(ctx, r, mutation, op, func(ctx context.Context, c *sql.Conn) (LeaseReply, error) { return mutateBoardLease(ctx, c, q) })
}
func (r *LocalRegistry) StopActor(ctx context.Context, actor string) (bool, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		if _, e := fenceBoardActor(ctx, c, actor); e != nil {
			return false, e
		}
		return actorStopped(ctx, c, actor)
	})
}
func (r *LocalRegistry) Receipt(ctx context.Context, q ReceiptQuery) (ReceiptReply, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (ReceiptReply, error) {
		reply := ReadReceipt(ctx, c, q)
		return reply, reply.connectionErr
	})
}

// ObservedAttachment checks the previous connection on the registry owner.
// The collector holds its scan lock through the check and attachment, including
// when a rolled-back transaction is retried after the first scan.
func (r *LocalRegistry) ObservedAttachment(ctx context.Context, serial, connection string) (bool, error) {
	return useLocalOp(ctx, r, false, "observed-attachment", func(ctx context.Context, c *sql.Conn) (bool, error) {
		return terminalIdentityProof(ctx, c, serial, connection)
	})
}

// Attach checks the short-lived handoff after waiting for write admission and
// again within the transaction. An expired or replaced UART is never linked.
func (r *LocalRegistry) Attach(ctx context.Context, serial, connection string, reopened *ReopenedPort, valid func() bool) error {
	if reopened != nil && (valid == nil || reopened.Path == "" || reopened.Device == "" ||
		!validIdentityPath(reopened.Path) || !validIdentityPath(reopened.Device)) {
		return &QueueFailure{400, "invalid reconnected serial port"}
	}
	req := boardIdentityRequest{Action: "attach-connection", Serial: serial, ConnectionID: &connection, reopened: reopened}
	_, err := useLocalOp(ctx, r, true, "attach", func(ctx context.Context, c *sql.Conn) (boardIdentityReply, error) {
		return mutateObservedIdentity(ctx, c, req, valid)
	})
	return err
}

type PortHistoryRequest = portHistoryRequest
type PortHistoryReply = portHistoryReply

func (r *LocalRegistry) PortHistory(ctx context.Context, q PortHistoryRequest) (PortHistoryReply, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (PortHistoryReply, error) { return readPortHistory(ctx, c, q) })
}

type PreferenceRequest = devicePreferencesRequest
type PreferenceReply = devicePreferencesReply
type PreferenceBoard = preferenceBoard
type PreferencePort = preferencePort
type PreferenceConfig = preferenceConfiguration
type PreferenceConnection = preferenceConnection

func ValidLabel(s string) bool { return validRegistryLabel(s) }
func (r *LocalRegistry) Preferences(ctx context.Context, q PreferenceRequest) (PreferenceReply, error) {
	return useLocal(ctx, r, q.Action == "apply", func(ctx context.Context, c *sql.Conn) (PreferenceReply, error) { return devicePreferences(ctx, c, q) })
}

type SwitchRequest = boardSwitchRequest
type SwitchReply = boardSwitchReply

// OpenPort rotates only the connection. Every scan that keeps a reader
// leaves the previous connection alone. A failed lookup must stop attachment,
// since treating a configured console as a new board could start a probe.
func (r *LocalRegistry) OpenPort(ctx context.Context, path, connection string) (string, error) {
	return useLocalOp(ctx, r, true, "open-port", func(ctx context.Context, c *sql.Conn) (string, error) {
		id, _, err := managedPort(ctx, c, path)
		if err != nil || id == "" {
			return "", err
		}
		return desktopTransaction(ctx, c, func(tx *sql.Tx) (string, error) {
			if _, err := tx.ExecContext(ctx, `UPDATE link_leases SET state='recovery',updated=?
				WHERE state='active' AND serial=? AND connection_id<>?`, desktopJournalTime(), PortControlPrefix+id, connection); err != nil {
				return "", err
			}
			_, err := tx.ExecContext(ctx, "UPDATE managed_ports SET connection_id=? WHERE path=?", connection, path)
			return id, err
		})
	})
}

func (r *LocalRegistry) Switch(ctx context.Context, q SwitchRequest) (SwitchReply, error) {
	return useLocal(ctx, r, q.Action == "apply", func(ctx context.Context, c *sql.Conn) (SwitchReply, error) { return boardSwitch(ctx, c, q) })
}

type BoardLogin = boardSSHLogin

// CommitWiring serializes validation and an atomic settings replacement
// with task admission. The callback must not re-enter the registry.
func (r *LocalRegistry) CommitWiring(ctx context.Context, targets map[string]bool, slots []string, task string, save func() error) error {
	_, err := useLocal(ctx, r, true, func(c context.Context, conn *sql.Conn) (bool, error) {
		if err := checkControlWiring(c, conn, targets, slots, task); err != nil {
			return false, err
		}
		if err := c.Err(); err != nil {
			return false, err
		}
		return true, save()
	})
	return err
}

func (r *LocalRegistry) BoardLogin(ctx context.Context, serial string) (*BoardLogin, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (*BoardLogin, error) { return readBoardSSHLogin(ctx, c, serial) })
}
