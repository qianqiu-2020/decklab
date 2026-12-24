package stationuart

import (
	"errors"
	"fmt"
)

// Conflict is a point-in-time observation, never a lease or a board identity.
// Only the station owner may see the local process details.
type Conflict struct {
	Kind    string
	PID     int
	Process string
}

var (
	ErrPortBusy   = errors.New("串口已被占用")
	ErrPortDenied = errors.New("串口访问被拒绝")
)

func OpenConflict(err error) *Conflict {
	switch {
	case errors.Is(err, ErrPortBusy):
		return &Conflict{Kind: "busy"}
	case errors.Is(err, ErrPortDenied):
		return &Conflict{Kind: "access_denied"}
	}
	return nil
}

// Only classify errors from opening the device. A later driver configuration
// failure is not evidence of another user. Preserve the OS error for callers.
func openError(err, denied error, busy ...error) error {
	if errors.Is(err, denied) {
		return fmt.Errorf("%w: %w", ErrPortDenied, err)
	}
	for _, code := range busy {
		if errors.Is(err, code) {
			return fmt.Errorf("%w: %w", ErrPortBusy, err)
		}
	}
	return err
}
