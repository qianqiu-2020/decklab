package stationtask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

const terminalAuditRecordOperation = "terminal-audit-record"
const terminalAuditPrepareOperation = "terminal-audit-prepare"
const maxParallelTerminalAudits = 32

// TerminalAuditParallel is only installed by the guarded production owner.
// Interrupt must unblock the registry input when the reply stream fails.
type TerminalAuditParallel struct {
	Confirm   func() error
	Interrupt func()
}

type terminalShardWrites struct {
	mu    sync.Mutex
	tails map[string]chan struct{}
}

func (writes *terminalShardWrites) previous(key string) <-chan struct{} {
	writes.mu.Lock()
	defer writes.mu.Unlock()
	return writes.tails[key]
}

func (writes *terminalShardWrites) reserve(key string) (<-chan struct{}, func()) {
	writes.mu.Lock()
	defer writes.mu.Unlock()
	if writes.tails == nil {
		writes.tails = make(map[string]chan struct{})
	}
	previous, done := writes.tails[key], make(chan struct{})
	writes.tails[key] = done
	return previous, func() {
		writes.mu.Lock()
		defer writes.mu.Unlock()
		if writes.tails[key] == done {
			delete(writes.tails, key)
		}
		close(done)
	}
}

type terminalShardWork struct {
	key string
	run func(context.Context) (terminalInputAuditReply, error)
}

type parallelTerminalAudit struct {
	guard   TerminalAuditParallel
	writes  *terminalShardWrites
	record  func(context.Context, terminalInputAuditRequest) (terminalShardWork, error)
	prepare func(context.Context, terminalInputAuditRequest) (terminalShardWork, error)
}

func (a *terminalInputAudit) admitRecord(ctx context.Context, req terminalInputAuditRequest) (terminalShardWork, error) {
	// The inherited parallel protocol only accepts serial records.
	if req.SID != "serial" {
		return terminalShardWork{}, terminalAuditInvalid
	}
	return a.admitPreparedRecord(ctx, req)
}

func (a *terminalInputAudit) admitPreparedRecord(ctx context.Context, req terminalInputAuditRequest) (terminalShardWork, error) {
	if !a.writeShards || req.Action != "record" || req.AuditKey == "" || !validTerminalAuditRequest(req) {
		return terminalShardWork{}, terminalAuditInvalid
	}
	key, err := a.establishedRecordKey(ctx, req)
	if err != nil {
		return terminalShardWork{}, a.report(err)
	}
	snapshot, err := a.files.check(key)
	if err != nil {
		return terminalShardWork{}, a.report(err)
	}
	// The detached worker only touches this shard. It cannot use a.main.
	return terminalShardWork{key: key, run: func(ctx context.Context) (terminalInputAuditReply, error) {
		if err := a.files.recheck(snapshot, key); err != nil {
			return terminalInputAuditReply{}, a.report(err)
		}
		if err := a.recordShard(ctx, req, key, snapshot); err != nil {
			return terminalInputAuditReply{}, a.report(err)
		}
		return terminalInputAuditReply{}, a.report(a.files.recheck(snapshot, key))
	}}, nil
}

func (a *terminalInputAudit) admitPrepare(ctx context.Context, req terminalInputAuditRequest) (terminalShardWork, error) {
	if !a.writeShards || req.Action != "prepare" || !validTerminalAuditRequest(req) {
		return terminalShardWork{}, terminalAuditInvalid
	}
	// Resolve the route on the registry thread before opening a shard off-thread.
	key, err := a.ensureRoute(ctx, req.Serial)
	if err != nil {
		return terminalShardWork{}, a.report(err)
	}
	snapshot, err := a.files.check(key)
	if err != nil {
		return terminalShardWork{}, a.report(err)
	}
	return terminalShardWork{key: key, run: func(ctx context.Context) (terminalInputAuditReply, error) {
		ticket, err := a.prepareShard(ctx, req.Serial, key, snapshot)
		return terminalInputAuditReply{AuditKey: ticket}, a.report(err)
	}}, nil
}

type registryAuditDispatch struct {
	ctx       context.Context
	cancel    context.CancelFunc
	output    io.Writer
	outputMu  sync.Mutex
	audit     *parallelTerminalAudit
	slots     chan struct{}
	pending   sync.WaitGroup
	firstFail sync.Once
	failure   error // read after pending.Wait
}

func (dispatch *registryAuditDispatch) fail(err error) {
	dispatch.firstFail.Do(func() {
		dispatch.failure = err
		dispatch.cancel()
		dispatch.audit.guard.Interrupt()
	})
}

func (dispatch *registryAuditDispatch) write(reply registryReply) error {
	return dispatch.writeAndRetire(reply, nil)
}

func (dispatch *registryAuditDispatch) writeAndRetire(reply registryReply, retire func()) error {
	dispatch.outputMu.Lock()
	defer dispatch.outputMu.Unlock()
	if retire != nil {
		// Free the slot before the peer sees the reply and submits more work.
		// The writer lock keeps the reply ahead of a same-shard successor.
		retire()
	}
	if err := dispatch.ctx.Err(); err != nil {
		return err
	}
	if err := writeRegistryReply(dispatch.output, reply); err != nil {
		dispatch.fail(err)
		return err
	}
	return nil
}

func (dispatch *registryAuditDispatch) start(header registryHeader, line []byte,
	admit func(context.Context, terminalInputAuditRequest) (terminalShardWork, error)) error {
	reply := registryReply{Version: RegistryProtocolVersion, Sequence: header.Sequence,
		ReceiptReply: readFailure(400, "invalid registry request")}
	var frame struct {
		registryHeader
		terminalInputAuditRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&frame) != nil {
		return dispatch.write(reply)
	}
	select {
	case dispatch.slots <- struct{}{}:
	default:
		reply.ReceiptReply = readFailure(429, "too many pending terminal audits")
		return dispatch.write(reply)
	}
	ctx, cancel := context.WithTimeout(dispatch.ctx, registryRequestTimeout)
	job, err := admit(ctx, frame.terminalInputAuditRequest)
	if err != nil {
		defer cancel()
		<-dispatch.slots
		reply, err = mutationReply(ctx, reply, err)
		if err != nil {
			return err
		}
		return dispatch.write(reply)
	}
	previous, finish := dispatch.audit.writes.reserve(job.key)
	dispatch.pending.Go(func() {
		defer cancel()
		retire := sync.OnceFunc(func() {
			finish()
			<-dispatch.slots
		})
		defer retire()
		if previous != nil {
			// Even a cancelled request cannot release its successor before
			// the previous same-shard request has stopped touching the file.
			<-previous
		}
		dispatch.execute(ctx, reply, job, retire)
	})
	return nil
}

func (dispatch *registryAuditDispatch) execute(ctx context.Context, reply registryReply, job terminalShardWork, retire func()) {
	reply.ReceiptReply = readFailure(503, terminalAuditUnavailable.Detail)
	if ctx.Err() == nil {
		if err := dispatch.audit.guard.Confirm(); err != nil {
			dispatch.fail(errors.Join(errRegistryGuard, err))
			return
		}
		result, err := job.run(ctx)
		if err := dispatch.audit.guard.Confirm(); err != nil {
			dispatch.fail(errors.Join(errRegistryGuard, err))
			return
		}
		if err == nil && ctx.Err() == nil {
			reply.ReceiptReply = ReceiptReply{Status: 200}
			reply.TerminalAudit = &result
		}
	}
	_ = dispatch.writeAndRetire(reply, retire)
}
