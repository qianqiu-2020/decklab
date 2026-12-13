//go:build decklab_registry_slice

package stationtransfer

import (
	"context"
	"io"
	"time"
)

type stream struct {
	read   *io.PipeReader
	write  *io.PipeWriter
	done   chan error
	cancel context.CancelFunc
	timer  *time.Timer
}

const streamIdle = 120 * time.Second

// One command transports the entire binary payload. Closing both ends on
// cancellation also interrupts a channel that stopped consuming its stdin.
func (t *Transfer) openStream(parent context.Context) *stream {
	if t.binary != nil {
		return t.binary
	}
	ctx, cancel := context.WithCancel(parent)
	src, dst := io.Pipe()
	b := &stream{read: src, write: dst, done: make(chan error, 1), cancel: cancel, timer: time.AfterFunc(streamIdle, cancel)}
	stop := context.AfterFunc(ctx, func() { src.CloseWithError(ctx.Err()); dst.CloseWithError(ctx.Err()) })
	upload := t.Direction == "upload"
	command := "test -f " + t.target + " && test -r " + t.target + " && cat < " + t.target
	if upload {
		command = "umask 077; " + t.owns() + " && [ -f " + t.file + " ] && [ ! -L " + t.file + " ] && [ ! -s " + t.file + " ] && cat >> " + t.file
	}
	run := t.link.Pipe
	go func() {
		var e error
		if upload {
			e = run(ctx, command, src, io.Discard)
			src.CloseWithError(e)
		} else {
			e = run(ctx, command, nil, dst)
			dst.CloseWithError(e)
		}
		stop()
		b.done <- e
	}()
	t.binary = b
	return b
}
func (t *Transfer) send(ctx context.Context, data []byte) error {
	b := t.openStream(ctx)
	if e := ctx.Err(); e != nil {
		return e
	}
	if n, e := b.write.Write(data); e != nil || n != len(data) {
		return fail(502, "文件写入未确认")
	}
	b.timer.Reset(streamIdle)
	return nil
}
func (t *Transfer) receive(ctx context.Context, n int) ([]byte, error) {
	b := t.openStream(ctx)
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	data := make([]byte, n)
	if _, e := io.ReadFull(b.read, data); e != nil {
		return nil, fail(502, "文件读取提前结束")
	}
	b.timer.Reset(streamIdle)
	return data, nil
}
func (t *Transfer) endStream(abort bool) error {
	b := t.binary
	if b == nil {
		return nil
	}
	t.binary = nil
	defer b.cancel()
	defer b.timer.Stop()
	var extra bool
	if abort {
		b.cancel()
		b.read.Close()
		b.write.Close()
	} else if t.Direction == "upload" {
		b.write.Close()
	} else {
		var buf [1]byte
		n, e := b.read.Read(buf[:])
		extra = n != 0 || e != io.EOF
		b.read.Close()
	}
	if e := <-b.done; !abort && (e != nil || extra) {
		return fail(502, "文件流长度或退出回执未确认")
	}
	return nil
}
