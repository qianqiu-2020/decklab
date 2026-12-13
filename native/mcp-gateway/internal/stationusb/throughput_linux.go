package stationusb

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const LinuxRoot = "/sys/bus/usb/devices"

type rateCache struct {
	mu     sync.Mutex
	at     time.Time
	result node
}

var linuxRates rateCache

func LinuxThroughput(ctx context.Context) node {
	return linuxRates.measure(ctx, LinuxRoot, "/run/decklab-usb-throughput.sock")
}

func (c *rateCache) measure(ctx context.Context, root, socket string) node {
	if !c.mu.TryLock() {
		return node{"available": true, "pending": true}
	}
	defer c.mu.Unlock()
	if time.Since(c.at) < 300*time.Millisecond {
		return c.result
	}
	d := rates(ctx, root, socket)
	if ctx.Err() == nil {
		c.at = time.Now()
		c.result = d
	}
	return d
}

func rates(ctx context.Context, root, socket string) node {
	failed := node{"available": false, "reason": "当前控制机无法读取 USB 实时速率。"}
	entries, err := os.ReadDir(root)
	if err != nil {
		return failed
	}
	before := map[string]Instance{}
	for _, e := range entries {
		if id, _ := instance(root, e.Name()); id.Known() {
			before[e.Name()] = id
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return failed
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return failed
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	const limit = 256 << 10
	line, err := bufio.NewReader(io.LimitReader(conn, limit+1)).ReadBytes('\n')
	var s sample
	if err != nil && err != io.EOF || len(line) > limit || json.Unmarshal(line, &s) != nil || s.Seconds < 0.9 || s.Seconds > 2 || s.Counts == nil {
		return failed
	}
	devices := node{}
	for path, gen := range before {
		if after, _ := instance(root, path); after != gen {
			continue
		}
		bus, _, _ := strings.Cut(path, "-")
		pair := s.Counts[bus+":"+strconv.FormatUint(gen.Address, 10)]
		devices[path] = node{"instance": gen.Key(), "tx_bytes_per_second": math.RoundToEven(float64(pair[0]) / s.Seconds), "rx_bytes_per_second": math.RoundToEven(float64(pair[1]) / s.Seconds)}
	}
	return node{"available": true, "dropped": s.Dropped, "devices": devices}
}
