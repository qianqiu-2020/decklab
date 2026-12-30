//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"time"
)

// InputAuditIssue reports only directory problems visible without opening
// any database. The directory is created lazily on the first audited input.
func (r *LocalRegistry) InputAuditIssue() string {
	if r == nil || r.audit == nil || !r.audit.writeShards {
		return ""
	}
	info, err := os.Lstat(r.audit.files.directory)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil || !info.IsDir() {
		return "directory-unavailable"
	}
	if terminalAuditWritableByOthers(info) {
		return "directory-permissions"
	}
	return ""
}

// Resolve the immutable audit route and reserve its position on the pinned
// writer. The caller then performs the file I/O synchronously, without holding
// up any other board. No write is acknowledged before its own audit commits.
func (r *LocalRegistry) auditFile(ctx context.Context, op string, q AuditRequest) (reply AuditReply, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case r.auditSlots <- struct{}{}:
		defer func() { <-r.auditSlots }()
	case <-ctx.Done():
		return reply, ctx.Err()
	}
	var previous <-chan struct{}
	var finish func()
	admit := r.audit.admitPreparedRecord
	if q.Action == "prepare" {
		admit = r.audit.admitPrepare
	}
	job, err := useLocalOp(ctx, r, true, op+"-route", func(ctx context.Context, _ *sql.Conn) (terminalShardWork, error) {
		work, err := admit(ctx, q)
		if err == nil {
			previous, finish = r.audit.shardWrites.reserve(work.key)
			r.auditJobs.Add(1) // Close holds the same gate before waiting.
		}
		return work, err
	})
	if err != nil {
		return reply, err
	}
	defer r.auditJobs.Done()
	defer finish()
	started := time.Now()
	if previous != nil {
		// Even on cancellation we cannot let a successor overtake a pending
		// commit, or close the collector while that commit is outstanding.
		<-previous
	}
	acquired := time.Now()
	defer func() { r.timings.record(op, started, acquired, err) }()
	deadline, _ := ctx.Deadline()
	work, stop := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer stop()
	if work.Err() != nil {
		return reply, terminalAuditUnavailable
	}
	return job.run(work)
}
