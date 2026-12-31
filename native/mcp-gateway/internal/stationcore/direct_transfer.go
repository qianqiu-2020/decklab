//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationtransfer"
)

// Transfer state lives for one connection only. Per-request cancellation
// never grants another writer permission to interleave a console command.
type directTransfer struct {
	mu            sync.Mutex
	actor, client string
	generation    int64
	ctx           context.Context
	cancel        context.CancelFunc
	last          time.Time
	file          *stationtransfer.Transfer
}

func (c console) transferLink() stationtransfer.Link {
	blocked := false
	return stationtransfer.Link{Eval: func(ctx context.Context, script string, timeout time.Duration) (string, error) {
		if blocked {
			return "", problem(409, "serial transfer frame unconfirmed")
		}
		cc := c
		cc.ctx = ctx
		reply, e := cc.run(script, timeout, true, nil, nil)
		// A verification or abort must never enter a pending receiver.
		blocked = c.turns && e != nil
		if errors.Is(e, context.DeadlineExceeded) && ctx.Err() == nil {
			return "", problem(502, "serial transfer acknowledgement timed out")
		}
		return reply, e
	}}
}

func (d *directTransfer) release(a *attachment) {
	if !a.transfer.CompareAndSwap(d, nil) {
		return
	}
	d.cancel()
	if d.file != nil {
		d.file.Stop()
	}
	a.write.Unlock()
}

func (d *directTransfer) watch(a *attachment, idle time.Duration) {
	timer := time.NewTimer(idle)
	defer timer.Stop()
	for {
		expired := false
		select {
		case <-a.stop:
			d.cancel()
		case <-d.ctx.Done():
		case <-timer.C:
			expired = true
		}
		d.mu.Lock()
		if a.transfer.Load() != d {
			d.mu.Unlock()
			return
		}
		if expired && d.ctx.Err() == nil {
			if left := idle - time.Since(d.last); left > 0 {
				timer.Reset(left)
				d.mu.Unlock()
				continue
			}
			if d.file != nil {
				ctx, stop := context.WithTimeout(d.ctx, 12*time.Second)
				_ = d.file.Abort(ctx)
				stop()
			}
		}
		d.release(a)
		d.mu.Unlock()
		return
	}
}

func (s *Station) transferFile(r request) (object, error) {
	v, e := r.target(s)
	if e != nil {
		return nil, e
	}
	if !v.live() || v.connection() != text(r.data, "connection_id") {
		return nil, problem(409, "serial connection changed")
	}
	a := v.a
	start := r.path == "file-transfer/start"
	d := a.transfer.Load()
	if start {
		if d != nil {
			return nil, problem(409, "file transfer in progress")
		}
		if !a.write.TryLock() {
			return nil, problem(423, "serial input busy")
		}
		if s.ctx.Err() != nil || a.stopping.Load() {
			a.write.Unlock()
			return nil, problem(409, "serial connection changed")
		}
		ctx, stop := context.WithCancel(s.ctx)
		d = &directTransfer{ctx: ctx, cancel: stop, actor: r.actor, client: r.client, generation: r.generation, last: time.Now()}
		d.mu.Lock()
		a.transfer.Store(d)
		s.workers.Go(func() { d.watch(a, stationtransfer.Idle) })
	} else {
		if d == nil || r.actor != d.actor || r.client != d.client || d.generation != r.generation {
			return nil, problem(409, "file transfer not active for this terminal")
		}
		if !d.mu.TryLock() {
			return nil, problem(409, "file transfer request in progress")
		}
		if d != a.transfer.Load() || d.file == nil || text(r.data, "id") != d.file.ID {
			d.mu.Unlock()
			return nil, problem(409, "file transfer changed")
		}
	}
	defer d.mu.Unlock()
	keep := !start
	defer func() {
		if !keep {
			d.release(a)
		}
	}()
	ctx, cancel := context.WithTimeout(d.ctx, 330*time.Second)
	defer cancel()
	detach := context.AfterFunc(r.ctx, cancel)
	defer detach()
	// The transfer holds a.write from start to finish. Like any other
	// UART writer, recheck only the UART, board and recovery fences.
	if e = s.checkUART(ctx, r, v, true, ""); e != nil {
		return nil, e
	}
	d.last = time.Now()
	defer func() { d.last = time.Now() }()
	defer a.begin(ctx, cancel, "file-transfer", r.actor, 330*time.Second)()
	activity := func(action, detail string) error {
		if v.serial() == "" {
			return nil
		}
		return s.registry.TransferActivity(d.ctx, v.serial(), r.actor, "file-transfer-"+action, detail)
	}
	switch r.path {
	case "file-transfer/start":
		direction := text(r.data, "direction")
		size := int64(0)
		if direction == "upload" {
			size, e = intField(r.data, "size", -1, 0, 1<<63-1)
			if e != nil || size < 0 {
				return nil, problem(400, "invalid upload size")
			}
		}
		path := text(r.data, "path")
		if !stationtransfer.ValidPath(path) || (direction != "upload" && direction != "download") {
			return nil, problem(400, "invalid file transfer parameters")
		}
		j := &job{ctx: ctx, s: s, target: v, r: r, kind: "file-transfer"}
		c, e := j.console()
		if e != nil {
			return nil, e
		}
		if e = c.ensure(); e != nil {
			return nil, e
		}
		t, e := stationtransfer.Start(ctx, c.transferLink(), direction, path, size, r.data["overwrite"] == true)
		d.file = t
		if e == nil {
			e = activity("start", fmt.Sprintf("%s %s (%d bytes)", direction, t.Path, t.Size))
		}
		if e != nil {
			if t != nil {
				_ = t.Abort(d.ctx)
			}
			return nil, e
		}
		keep = true
		return object{"id": t.ID, "direction": direction, "path": path, "size": t.Size, "sha256": optional(t.SHA256), "chunk_size": t.ChunkSize, "batch_size": t.BatchSize, "offset": 0, "gzip_available": t.Gzip}, nil
	case "file-transfer/abort":
		keep = false
		if e = d.file.Abort(ctx); e != nil {
			return nil, e
		}
		return object{"id": d.file.ID, "aborted": true}, activity("abort", d.file.ID)
	case "file-transfer/finish":
		t := d.file
		if e = t.Finish(ctx, ""); e != nil {
			return nil, e
		}
		keep = false
		return object{"id": t.ID, "direction": t.Direction, "path": t.Path, "size": t.Size, "sha256": t.SHA256}, activity("finish", fmt.Sprintf("%s %s (%d bytes, sha256 %s)", t.Direction, t.Path, t.Size, t.SHA256))
	}
	return transferChunk(ctx, r, d.file)
}

func transferChunk(ctx context.Context, r request, t *stationtransfer.Transfer) (object, error) {
	offset, e := intField(r.data, "offset", -1, 0, 1<<63-1)
	if e != nil || offset != t.Offset || offset >= t.Size {
		return nil, problem(409, "分块偏移不匹配")
	}
	batch := r.path == "file-transfer/batch"
	out := object{"id": t.ID, "size": t.Size}
	if t.Direction == "upload" {
		input := text(r.data, "data_b64")
		if len(input) > base64.StdEncoding.EncodedLen(t.BatchSize) {
			return nil, problem(413, "批量数据长度无效")
		}
		data, e := base64.StdEncoding.DecodeString(input)
		if e != nil || strings.ContainsAny(input, "\r\n") {
			return nil, problem(400, "分块不是有效 base64")
		}
		if batch && (len(data) == 0 || len(data) > t.BatchSize || int64(len(data)) > t.Size-offset) {
			return nil, problem(413, "批量数据长度无效")
		}
		if e = t.Write(ctx, offset, data, batch); e != nil {
			return nil, e
		}
	} else {
		if batch {
			return nil, problem(400, "批量写入只支持上传")
		}
		data, e := t.Read(ctx, offset)
		if e != nil {
			return nil, e
		}
		out["data_b64"] = base64.StdEncoding.EncodeToString(data)
	}
	out["offset"], out["bytes"] = t.Offset, t.Offset-offset
	return out, nil
}
