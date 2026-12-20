//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/base64"
	"regexp"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
)

// window is shared by UART, ADB and SSH. Absolute positions always refer to
// bytes, including invalid UTF-8 and partial escape sequences.
type window struct {
	mu     sync.Mutex
	bytes  []byte
	head   int64
	start  int
	size   int
	closed bool
	signal chan struct{}
}

func newWindow(size int) *window {
	return &window{bytes: make([]byte, size), signal: make(chan struct{})}
}
func (w *window) append(b []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || len(b) == 0 {
		return
	}
	capacity := len(w.bytes)
	w.head += int64(len(b))
	if len(b) >= capacity {
		copy(w.bytes, b[len(b)-capacity:])
		w.start, w.size = 0, capacity
	} else {
		end := (w.start + w.size) % capacity
		n := copy(w.bytes[end:], b)
		copy(w.bytes, b[n:])
		w.start = (w.start + max(0, w.size+len(b)-capacity)) % capacity
		w.size = min(capacity, w.size+len(b))
	}
	if w.signal != nil {
		close(w.signal)
		w.signal = nil
	}
}

func (w *window) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.signal != nil {
		close(w.signal)
		w.signal = nil
	}
}
func (w *window) cursor() int64 { w.mu.Lock(); defer w.mu.Unlock(); return w.head }

type page struct {
	Start     int64  `json:"start_off"`
	End       int64  `json:"off"`
	Head      int64  `json:"head_off"`
	Gap       bool   `json:"gap"`
	Truncated int64  `json:"truncated_bytes"`
	More      bool   `json:"more"`
	Data      []byte `json:"data_b64"`
}

func (w *window) read(ctx context.Context, off int64, mode string, limit int, wait time.Duration) page {
	w.mu.Lock()
	if !w.closed && off == w.head && wait > 0 {
		if w.signal == nil {
			w.signal = make(chan struct{})
		}
		notify := w.signal
		w.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-notify:
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
		w.mu.Lock()
	}
	defer w.mu.Unlock()
	base := w.head - int64(w.size)
	from := min(w.head, max(base, off))
	first, end := from, w.head
	switch mode {
	case "tail":
		first = max(from, end-int64(limit))
	case "page":
		end = min(end, from+int64(limit))
	}
	b := make([]byte, end-first)
	start := (w.start + int(first-base)) % len(w.bytes)
	n := copy(b, w.bytes[start:])
	copy(b[n:], w.bytes)
	return page{first, end, w.head, off > 0 && off < base, first - from, end < w.head, b}
}
func (p page) fields(mode string) object {
	result := object{"off": p.End, "data_b64": base64.StdEncoding.EncodeToString(p.Data)}
	if mode != "" {
		result["start_off"], result["head_off"], result["gap"], result["truncated_bytes"], result["more"] = p.Start, p.Head, p.Gap, p.Truncated, p.More
	}
	return result
}

type object = map[string]any

var (
	escape  = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
	upload  = regexp.MustCompile(`(printf %s )[A-Za-z0-9+/=]{80,}( \| base64 -d)`)
	content = regexp.MustCompile(`^(SD_DATA=)[A-Za-z0-9+/=]+`)
)

func cleanLine(line []byte) string {
	line = bytes.TrimRight(line, "\r")
	line = line[bytes.LastIndexByte(line, '\r')+1:]
	return strings.TrimRight(strings.ToValidUTF8(string(escape.ReplaceAll(line, nil)), "�"), " \t")
}
func clipped(s string, limit int) string {
	for i := range s {
		if limit == 0 {
			return s[:i]
		}
		limit--
	}
	return s
}
func scrubLine(text string) string {
	if text == "--- 历史结束 ---" || strings.HasPrefix(text, "--- 以下为历史串口日志(") || strings.Contains(text, "__decklab_transfer=") || strings.Contains(text, "__decklab_transfer_nl=") || strings.Contains(text, `eval "$__decklab_transfer"`) {
		return ""
	}
	text = upload.ReplaceAllString(text, "$1[base64 omitted]$2")
	text = content.ReplaceAllString(text, "$1[base64 omitted]")
	return stationshell.WirelessPreview(text)
}
func preview(text string) string {
	return clipped(scrubLine(strings.TrimSpace(text)), 240)
}
