package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

const (
	exchangeTimeout = 5 * time.Second
	readLimit       = 16 * 1024
)

var statusLine = regexp.MustCompile(`^b0=[01] b1=[01] b2=[01] b3=[01]$`)

func executeControl(port string, baud int, action string, slot int) error {
	ctx, cancel := context.WithTimeout(context.Background(), exchangeTimeout)
	defer cancel()
	link, err := stationuart.OpenControlPort(port, baud, exchangeTimeout)
	if err != nil {
		return err
	}
	defer link.Close()
	return exchange(ctx, link, action, slot)
}

type console struct {
	ctx  context.Context
	link stationuart.ControlPort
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

func exchange(ctx context.Context, link stationuart.ControlPort, action string, slot int) error {
	if action != "reset" || slot < 0 || slot > 3 {
		return errors.New("invalid controller action or slot")
	}
	c := console{ctx: ctx, link: link}
	limited := &io.LimitedReader{R: c, N: readLimit}
	reader := bufio.NewReader(limited)
	if err := c.command("status"); err != nil {
		return err
	}
	if err := awaitLine(reader, statusLine.MatchString); err != nil {
		return err
	}
	// A response read ahead before the action cannot acknowledge this request.
	reader.Reset(limited)
	command := fmt.Sprintf("reset %d", slot)
	if err := c.command(command); err != nil {
		return err
	}
	return awaitLine(reader, func(line string) bool { return line == "ok: "+command })
}
