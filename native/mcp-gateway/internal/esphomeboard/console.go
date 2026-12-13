// Package esphomeboard communicates with a dedicated USB board-control console.
package esphomeboard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

const (
	readLimit    = 16 * 1024
	inspectLimit = 5 * time.Second
	ackLimit     = 5 * time.Second
	helpLine     = "reset <n> | fastboot <n> | power <n> [sec] | status"
)

var statusLine = regexp.MustCompile(`^b0=[01] b1=[01] b2=[01] b3=[01]$`)

// Link is the station's exclusively opened serial control port. Callers own
// port acquisition and release, including coordination with terminal readers.
type Link interface {
	Read(context.Context, []byte) (int, error)
	Write(context.Context, []byte) (int, error)
}

type Outcome string

// Written confirms that the serial port accepted the whole command.
// Acknowledged confirms the controller's matching receipt for that command.
const (
	NotIssued    Outcome = "not-issued"
	Unknown      Outcome = "unknown"
	Written      Outcome = "written"
	Acknowledged Outcome = "acknowledged"
)

// Controller is an identified console reserved for one dispatch on this link.
type Controller struct {
	link Link
	used atomic.Bool
}

// IsHelpLine recognizes the controller's known console grammar without relying
// on USB class/vendor IDs or an echo of the command.
func IsHelpLine(line string) bool {
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r") == helpLine
}

// Inspect identifies a controller on the caller's already reserved link using
// two read-only commands. The status bits identify the console protocol.
func Inspect(ctx context.Context, link Link) (*Controller, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	c := console{ctx: ctx, link: link}
	limited := &io.LimitedReader{R: c, N: readLimit}
	reader := bufio.NewReader(limited)
	if err := c.command("help"); err != nil {
		return nil, err
	}
	if err := awaitLine(reader, IsHelpLine); err != nil {
		return nil, err
	}
	reader.Reset(limited)
	if err := c.command("status"); err != nil {
		return nil, err
	}
	if err := awaitLine(reader, statusLine.MatchString); err != nil {
		return nil, err
	}
	return &Controller{link: link}, nil
}

// Supports is shared by the board-control provider and the action dispatcher.
func Supports(action string, slot int) bool {
	command, _ := commandFor(action, slot)
	return command != ""
}

// SerialCommand returns the legacy line and controller acknowledgement budget.
// A caller with an existing reader only needs the grammar, not another link.
func SerialCommand(action string, slot int) (string, time.Duration) {
	line, limit := commandFor(action, slot)
	if line == "" {
		return "", 0
	}
	return line, limit - ackLimit + time.Second
}
func StatusLine(line string) bool { return statusLine.MatchString(line) }
func Acknowledges(line, command string) bool {
	receipt := "ok: " + command
	return line == receipt || strings.HasPrefix(command, "power ") && line == receipt+".0s"
}

func commandFor(action string, slot int) (string, time.Duration) {
	if slot < 0 || slot > 3 {
		return "", 0
	}
	switch action {
	case "reset":
		return fmt.Sprintf("reset %d", slot), ackLimit
	case "enter-download":
		return fmt.Sprintf("fastboot %d", slot), ackLimit
	case "wake":
		if slot == 0 {
			return "power 0 1", time.Second + ackLimit
		}
	case "power-on":
		if slot == 0 {
			return "power 0 3", 3*time.Second + ackLimit
		}
	case "power-off":
		if slot == 0 {
			return "power 0 8", 8*time.Second + ackLimit
		}
	}
	return "", 0
}

// Send makes one attempt on the same link passed to Inspect. A partial or
// interrupted command may have reached the controller and must not be retried.
func (p *Controller) Send(ctx context.Context, action string, slot int) (Outcome, error) {
	command, limit := commandFor(action, slot)
	if command == "" {
		return NotIssued, errors.New("unsupported controller action or slot")
	}
	if err := ctx.Err(); err != nil {
		return NotIssued, err
	}
	if !p.used.CompareAndSwap(false, true) {
		return Unknown, errors.New("controller dispatch already attempted")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	c := console{ctx: ctx, link: p.link}
	return dispatch(c, bufio.NewReader(&io.LimitedReader{R: c, N: readLimit}), command)
}

type console struct {
	ctx  context.Context
	link Link
}

func (c console) Read(buffer []byte) (int, error) { return c.link.Read(c.ctx, buffer) }

func (c console) command(text string) error {
	remaining := []byte(text + "\n")
	for len(remaining) != 0 {
		n, err := c.link.Write(c.ctx, remaining)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(remaining) {
			return io.ErrShortWrite
		}
		remaining = remaining[n:]
	}
	return nil
}

func awaitLine(reader *bufio.Reader, matches func(string) bool) error {
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if matches(line) {
			return nil
		}
		if strings.HasPrefix(line, "err:") {
			return errors.New("controller rejected the request")
		}
	}
}

func dispatch(c console, reader *bufio.Reader, command string) (Outcome, error) {
	if err := c.ctx.Err(); err != nil {
		return NotIssued, err
	}
	if err := c.command(command); err != nil {
		return Unknown, err
	}
	if err := awaitLine(reader, func(line string) bool {
		return Acknowledges(line, command)
	}); err != nil {
		return Written, err
	}
	return Acknowledged, nil
}

// ResetLegacy preserves the original status and acknowledgement exchange for
// installations that use the reset-only external driver manifest.
func ResetLegacy(ctx context.Context, link Link, slot int) (Outcome, error) {
	if slot < 0 || slot > 3 {
		return NotIssued, errors.New("invalid controller slot")
	}
	c := console{ctx: ctx, link: link}
	limited := &io.LimitedReader{R: c, N: readLimit}
	reader := bufio.NewReader(limited)
	if err := c.command("status"); err != nil {
		return NotIssued, err
	}
	if err := awaitLine(reader, statusLine.MatchString); err != nil {
		return NotIssued, err
	}
	// Evidence read ahead before dispatch cannot acknowledge the action.
	reader.Reset(limited)
	return dispatch(c, reader, fmt.Sprintf("reset %d", slot))
}
