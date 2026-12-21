package stationadb

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"
)

// SSHScope describes an already checked execution lease. It never contains
// the lease token. Device includes the boot and the USB enumeration.
type SSHScope struct {
	Actor, Client, Connection, Lease string
	Authorization, Generation        int64
	Device                           Device
	UART                             bool
}

type sshBinding struct {
	SSHScope
	address, user, source, keys, enrolled, signer string
	port                                          int
	password                                      [32]byte
}

// SSHReuse belongs to one attachment. Only a verified idle transport can be
// borrowed. Each command still gets a new SSH exec channel, never a PTY or
// the previous command's shell, environment or input.
type SSHReuse struct {
	mu      sync.Mutex
	binding sshBinding
	until   time.Time
	idle    *sshChannel
	timer   *time.Timer
	epoch   uint64
}

func (p *SSHReuse) take() *sshChannel {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	previous := p.idle
	p.idle = nil
	p.binding = sshBinding{}
	p.until = time.Time{}
	p.epoch++
	return previous
}

// Drop also invalidates a pending return after concurrent revocation or
// release. Active commands are stopped by the ordinary job cancellation.
func (p *SSHReuse) Drop(actor string) {
	p.drop(actor, 0)
}

// DropLease evicts only this attachment's matching SSH generation.
func (p *SSHReuse) DropLease(generation int64) {
	if generation > 0 {
		p.drop("", generation)
	}
}

func (p *SSHReuse) drop(actor string, generation int64) {
	p.mu.Lock()
	var idle *sshChannel
	if (actor == "" || p.binding.Actor == actor) && (generation == 0 || p.binding.Generation == generation) {
		idle = p.take()
	}
	p.mu.Unlock()
	if idle != nil {
		idle.Close()
	}
}

func (p *SSHReuse) put(idle *sshChannel, binding sshBinding, epoch uint64, expires time.Time) {
	p.mu.Lock()
	ttl := min(30*time.Second, time.Until(expires))
	if epoch != p.epoch || ttl <= 0 {
		p.mu.Unlock()
		idle.Close()
		return
	}
	p.idle = idle
	p.binding = binding
	p.until = time.Now().Add(ttl)
	p.timer = time.AfterFunc(ttl, func() {
		p.mu.Lock()
		if p.idle != idle {
			p.mu.Unlock()
			return
		}
		p.take()
		p.mu.Unlock()
		idle.Close()
	})
	p.mu.Unlock()
}

// Open is called only after repeating the regular host key and board probes.
// Reconnecting is safe here because no command has been sent. Run itself
// never reconnects or replays anything.
func (p *SSHReuse) Open(ctx context.Context, scope SSHScope, expires time.Time, o SSHOptions, public string,
	open func(context.Context, SSHOptions, string) (Channel, error),
) (Channel, error) {
	if scope.Lease == "" || scope.Generation <= 0 || scope.Actor == "" || scope.Connection == "" ||
		scope.Device.Serial == "" || !ValidBoot(scope.Device.BootID) || !expires.After(time.Now()) {
		return open(ctx, o, public)
	}
	b := sshBinding{SSHScope: scope, address: o.Address, port: o.Port, user: o.User, source: o.LoginSource,
		keys: HostKeyPins(public), enrolled: o.HostKeys, password: sha256.Sum256([]byte(o.Password))}
	if o.Signer != nil {
		b.signer = string(o.Signer.PublicKey().Marshal())
	}
	p.mu.Lock()
	reuse := b == p.binding && b.keys != "" && time.Now().Before(p.until)
	idle := p.take()
	// Track pending returns for revocation without retaining login data
	// after a failed connection or an unconfirmed exit.
	p.binding.Actor = scope.Actor
	p.binding.Generation = scope.Generation
	epoch := p.epoch
	p.mu.Unlock()
	park := func(ch *sshChannel) { p.put(ch, b, epoch, expires) }
	if idle != nil {
		if reuse {
			req := o.request()
			_, err := o.pinnedConfig(req, public)
			if err == nil && req.validLogin() && idle.newSession(ctx) {
				idle.park, idle.reused = park, true
				return idle, nil
			}
		}
		idle.Close()
		if ctx.Err() != nil {
			return nil, ErrSSHConnect
		}
	}
	ch, err := open(ctx, o, public)
	if c, ok := ch.(*sshChannel); ok && err == nil && b.keys != "" {
		c.park = park
	}
	return ch, err
}

func (c *sshChannel) newSession(ctx context.Context) bool {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if c.remote.SetDeadline(time.Now().Add(setupTimeout)) != nil {
		return false
	}
	session, err := c.client.NewSession()
	if err != nil || c.remote.SetDeadline(time.Time{}) != nil || !stop() || ctx.Err() != nil {
		return false
	}
	c.session = session
	return true
}

func ReusedSSH(ch Channel) bool {
	c, ok := ch.(*sshChannel)
	return ok && c.reused
}

// KeepSSH may be called only after the board exit marker and the durable
// terminal transition have both been observed. A normal deferred Close on
// every other path discards the connection.
func KeepSSH(ch Channel) {
	if c, ok := ch.(*sshChannel); ok && c.park != nil && c.exited {
		c.once.Do(func() {
			c.park(&sshChannel{sshCommandConnection: c.sshCommandConnection, stopped: c.stopped})
		})
	}
}
