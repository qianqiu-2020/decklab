package stationadb

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

const (
	comWriteChallenge byte = 20
	comWriteAnswer    byte = 21
	comWriteResult    byte = 22

	comOperationIDSize = 16
	comChallengeSize   = 24
	comResultSize      = 21
)

type comWriteStatus byte

const (
	comWriteComplete comWriteStatus = iota
	comWriteDenied
	comWriteCancelled
	comWriteFailed
	comWriteUnknown
)

var (
	errCOMWriteDenied   = errors.New("Windows COM 写入未获授权")
	errCOMWriteProtocol = errors.New("Windows COM 写入授权回执无效")
)

type comAuthorization struct {
	challenge [comChallengeSize]byte
	allowed   chan struct{}
}

// guardedCOMConversation owns only one write. It never closes the capture
// handle. A reader observes a half-close while the driver is still in I/O.
type guardedCOMConversation struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	client net.Conn
	size   int

	mu       sync.Mutex
	waiting  *comAuthorization
	attempt  uint32
	accepted int
	approved bool
}

func (c *guardedCOMConversation) authorize(_ context.Context, accepted int) error {
	auth := &comAuthorization{allowed: make(chan struct{}, 1)}
	// A peer must see each new challenge. Knowing the ordinal or a reply
	// from another write is insufficient to approve this attempt.
	if _, err := rand.Read(auth.challenge[:comOperationIDSize]); err != nil {
		return err
	}
	c.mu.Lock()
	if err := context.Cause(c.ctx); err != nil {
		c.mu.Unlock()
		return err
	}
	if c.waiting != nil || accepted < c.accepted || accepted >= c.size {
		c.mu.Unlock()
		return errCOMWriteProtocol
	}
	c.attempt++
	c.accepted = accepted
	c.approved = false
	binary.LittleEndian.PutUint32(auth.challenge[16:20], c.attempt)
	binary.LittleEndian.PutUint32(auth.challenge[20:24], uint32(accepted))
	c.waiting = auth
	c.mu.Unlock()

	if err := writeUARTFrame(c.client, frame{comWriteChallenge, auth.challenge[:]}); err != nil {
		c.cancel(err)
		return err
	}
	select {
	case <-auth.allowed:
		// EOF and the answer can be observed together.
		return context.Cause(c.ctx)
	case <-c.ctx.Done():
		return context.Cause(c.ctx)
	}
}

func (c *guardedCOMConversation) readAnswers(input io.Reader) {
	for {
		reply, err := readFrame(input)
		if err != nil {
			c.cancel(comWriteInputError(err))
			return
		}
		if reply.channel != comWriteAnswer || len(reply.data) != comChallengeSize+1 {
			c.cancel(errCOMWriteProtocol)
			return
		}
		c.mu.Lock()
		auth := c.waiting
		if auth == nil || !bytes.Equal(reply.data[:comChallengeSize], auth.challenge[:]) {
			c.mu.Unlock()
			c.cancel(errCOMWriteProtocol)
			return
		}
		c.waiting = nil
		decision := reply.data[comChallengeSize]
		if decision == 1 {
			c.approved = true
		}
		c.mu.Unlock()
		switch decision {
		case 0:
			c.cancel(errCOMWriteDenied)
			return
		case 1:
			auth.allowed <- struct{}{}
		default:
			c.cancel(errCOMWriteProtocol)
			return
		}
	}
}

func comWriteInputError(err error) error {
	var netErr net.Error
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return context.Canceled
	case errors.As(err, &netErr) && netErr.Timeout():
		return context.DeadlineExceeded
	default:
		return errCOMWriteProtocol
	}
}

func (c *guardedCOMConversation) result(count int, err error) (comWriteStatus, int) {
	c.mu.Lock()
	lastAccepted, approved := c.accepted, c.approved
	c.mu.Unlock()
	cause := context.Cause(c.ctx)
	switch {
	case count < lastAccepted || count > c.size || count > lastAccepted && !approved:
		return comWriteUnknown, lastAccepted
	case errors.Is(err, stationuart.ErrCOMWriteOutcomeUnknown):
		return comWriteUnknown, count
	case err == nil && count == c.size && approved:
		return comWriteComplete, count
	case err == nil || count == c.size:
		return comWriteUnknown, count
	case errors.Is(err, errCOMWriteDenied) || errors.Is(cause, errCOMWriteDenied):
		return comWriteDenied, count
	case errors.Is(err, errCOMWriteProtocol) || errors.Is(cause, errCOMWriteProtocol):
		return comWriteFailed, count
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || c.ctx.Err() != nil:
		return comWriteCancelled, count
	default:
		return comWriteFailed, count
	}
}

// The ready frame contains a 16-byte operation ID. Each challenge contains a
// fresh 16-byte nonce, a uint32 ordinal and a uint32 known prefix. The client
// echoes the 24-byte challenge followed by one allow (1) or deny (0) byte.
// The terminal result echoes the operation ID, then a uint32 known prefix
// and the status byte. All integers are little-endian. Unknown preserves only
// the confirmed prefix; the caller cannot infer that the rest was unsent.
func sendGuardedCOMResult(client net.Conn, id [comOperationIDSize]byte, status comWriteStatus, count int) error {
	var data [comResultSize]byte
	copy(data[:comOperationIDSize], id[:])
	binary.LittleEndian.PutUint32(data[16:20], uint32(count))
	data[20] = byte(status)
	return writeUARTFrame(client, frame{comWriteResult, data[:]})
}

func runGuardedCOMWrite(input io.Reader, client net.Conn, capture context.Context, port stationuart.GuardedCOMPort) error {
	var id [comOperationIDSize]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	deadline, stop := context.WithTimeout(capture, setupTimeout)
	defer stop()
	ctx, cancel := context.WithCancelCause(deadline)
	defer cancel(nil)
	readDeadline, _ := deadline.Deadline()
	if err := client.SetReadDeadline(readDeadline); err != nil {
		return err
	}
	stopWake := context.AfterFunc(deadline, func() { _ = client.SetReadDeadline(time.Now()) })
	defer stopWake()
	if err := writeUARTFrame(client, frame{readyChannel, id[:]}); err != nil {
		return err
	}
	pending, err := readFrame(input)
	if err != nil {
		status := comWriteFailed
		if !errors.Is(comWriteInputError(err), errCOMWriteProtocol) {
			status = comWriteCancelled
		}
		return sendGuardedCOMResult(client, id, status, 0)
	}
	if pending.channel != stdinChannel || len(pending.data) == 0 {
		return sendGuardedCOMResult(client, id, comWriteFailed, 0)
	}
	dialogue := &guardedCOMConversation{ctx: ctx, cancel: cancel, client: client, size: len(pending.data)}
	answersRead := make(chan struct{})
	go func() {
		defer close(answersRead)
		dialogue.readAnswers(input)
	}()
	count, err := port.WriteGuarded(ctx, pending.data, dialogue.authorize)
	status, count := dialogue.result(count, err)
	// Wake the reader and wait for it to stop before returning the receipt.
	// A read deadline leaves the write half of the reply socket available.
	_ = client.SetReadDeadline(time.Now())
	<-answersRead
	return sendGuardedCOMResult(client, id, status, count)
}
