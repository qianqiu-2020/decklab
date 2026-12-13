package stationflash

import (
	"context"
	"os"
	"sync"
)

// Verification is a one-way signal for one running write. Authorization and
// the verification phase are checked transactionally before Request is called.
// The executor alone decides when it can stop readback.
type Verification struct {
	mu        sync.Mutex
	requested bool
	path      string
	sent      bool
}

func (v *Verification) sendLocked() error {
	if v.sent || v.path == "" || !v.requested {
		return nil
	}
	file, e := os.OpenFile(v.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return &Failure{Status: 502, Message: "could not notify the readback worker"}
	}
	v.sent = true
	return file.Close()
}
func (v *Verification) Request() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.requested = true
	return v.sendLocked()
}
func (v *Verification) Requested() bool { v.mu.Lock(); defer v.mu.Unlock(); return v.requested }
func (v *Verification) attach(path string) (func(), error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.path != "" {
		return nil, badStream()
	}
	v.path = path
	v.sent = false
	if err := v.sendLocked(); err != nil {
		v.path = ""
		return nil, err
	}
	return func() { v.mu.Lock(); defer v.mu.Unlock(); v.path = "" }, nil
}

type verificationKey struct{}

func (v *Verification) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, verificationKey{}, v)
}
