package stationadb

import (
	"bufio"
	"context"
)

const controllerConflict byte = 17

type actionGate struct {
	ready  chan struct{}
	issued chan struct{}
}

// The supervisor owns the only commit frame. EOF also cancels a request
// blocked on external transport I/O or awaiting authorization.
func newActionGate(input *bufio.Reader, cancel context.CancelFunc, mayIssue bool) actionGate {
	gate := actionGate{ready: make(chan struct{}), issued: make(chan struct{}, 1)}
	go func() {
		defer cancel()
		if mayIssue {
			part, err := readFrame(input)
			if err != nil || part.channel != commandStart || len(part.data) != 0 {
				return
			}
			select {
			case <-gate.ready:
				gate.issued <- struct{}{}
			default:
				return
			}
		}
		_, _ = input.ReadByte()
	}()
	return gate
}

func (gate actionGate) wait(ctx context.Context) bool {
	select {
	case <-gate.issued:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
