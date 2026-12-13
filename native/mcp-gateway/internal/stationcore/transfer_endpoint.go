//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationtransfer"
)

// A transfer keeps a fixed channel and identity at each end. For USB and
// SSH every new shell verifies the serial AND boot before touching a file.
type fileEndpoint struct {
	v             view
	path, channel string
	remote        remoteCommand
	link          stationtransfer.Link
	release       func()
}

func (f *fileEndpoint) description() object {
	if f.v.a == nil {
		return object{"kind": "host"}
	}
	return object{"kind": "board", "device": f.v.key(), "serial": f.v.serial(), "connection_id": f.v.connection(), "channel": f.channel, "path": f.path}
}
func (f *fileEndpoint) guard(ctx context.Context, j *job) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := j.s.grants.CheckActor(ctx, j.r.actor, j.r.generation); e != nil {
		return e
	}
	if f.channel == "serial" {
		return j.s.checkUART(ctx, j.r, f.v, true, j.id)
	}
	if !f.v.live() || !j.s.current(f.v) {
		return problem(409, "device connection or identity changed")
	}
	_, e := j.s.registry.Lease(ctx, stationtask.LeaseRequest{Action: "check", Serial: f.v.serial(), Actor: j.r.actor, ClientID: j.r.client, Proof: j.admission.Proof})
	return e
}

func (f *fileEndpoint) open(j *job) error {
	if f.link.Eval != nil || f.v.a == nil {
		return nil
	}
	if e := f.guard(j.ctx, j); e != nil {
		return e
	}
	probe := *j
	probe.target = f.v
	if f.channel == "serial" {
		a := f.v.a
		if !a.write.TryLock() {
			return problem(423, "serial input busy")
		}
		end := a.begin(j.ctx, j.stop, j.kind, j.r.actor, stationtransfer.Idle)
		f.release = func() { end(); a.write.Unlock() }
		c, e := probe.console()
		if e != nil {
			return e
		}
		if e = c.ensure(); e != nil {
			return e
		}
		f.link = c.transferLink()
		return nil
	}
	c := &f.remote
	c.transport, c.registered = f.channel, j.s.adbPort(f.v.serial())
	d, e := j.s.findADB(j.ctx, f.v, false, nil)
	if c.transport == "ssh" && (errors.Is(e, stationadb.ErrOffline) || errors.Is(e, stationadb.ErrListing)) {
		c.uart = true
		c.serialPublic, e = c.hostKeys(&probe)
		if e != nil {
			return e
		}
	} else if e != nil {
		return problem(409, e.Error())
	} else {
		c.device = d
	}
	if e = c.current(&probe); e != nil {
		return e
	}
	run := func(ctx context.Context, script string, input io.Reader, out io.Writer) error {
		if e := f.guard(ctx, j); e != nil {
			return e
		}
		request, cc := probe, *c
		request.ctx, request.r.ctx = ctx, ctx
		ch, e := cc.open(&request)
		if e != nil {
			return e
		}
		defer ch.Close()
		if e = f.guard(ctx, j); e != nil {
			return e
		}
		if e = cc.current(&request); e != nil {
			return e
		}
		q := stationshell.Quote
		script = cc.device.IdentityScript() + `boot=$(cat /proc/sys/kernel/random/boot_id)
[ "$serial" = ` + q(cc.device.Serial) + ` ] && [ "$boot" = ` + q(cc.device.BootID) + ` ] || exit 97
exec /bin/sh -c ` + q(script)
		status, e := ch.Run(ctx, script, input, out, io.Discard)
		if e != nil {
			return problem(502, "传输命令未获确认")
		}
		if status == 97 {
			return problem(409, "板卡身份或本次启动已变化")
		}
		if status != 0 {
			return problem(502, "传输命令未完成")
		}
		return nil
	}
	f.link = stationtransfer.Link{Pipe: run, Eval: func(ctx context.Context, script string, wait time.Duration) (string, error) {
		limited, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		var output commandOutput
		e := run(limited, script, nil, &output)
		if e != nil {
			return "", e
		}
		if output.size > int64(len(output.head)) {
			return "", problem(502, "传输回复过长")
		}
		return string(output.head), nil
	}}
	return nil
}
func (f *fileEndpoint) close() {
	if f.release != nil {
		f.release()
	}
}
