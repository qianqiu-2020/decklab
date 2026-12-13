//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// ArchiveComponent follows the existing store's URL component encoding. Never
// permit a serial or its source label to become an arbitrary filesystem path.
func ArchiveComponent(serial, source string) (string, error) {
	if len(serial) > 100 || strings.TrimSpace(serial) == "" || strings.IndexFunc(serial, func(r rune) bool { return r < 32 }) >= 0 {
		return "", errors.New("invalid board serial")
	}
	var encoded strings.Builder
	for _, b := range []byte(strings.TrimSpace(serial)) {
		if b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || strings.IndexByte("-_.~", b) >= 0 {
			encoded.WriteByte(b)
		} else {
			fmt.Fprintf(&encoded, "%%%02X", b)
		}
	}
	name := encoded.String()
	if name == "." || name == ".." {
		name = strings.ReplaceAll(name, ".", "%2E")
	}
	switch source {
	case "eeprom-onie", "device-tree", "uboot-injected", "usb-link", "verified-correction", "verified-manual", "redfish":
		return name, nil
	case "soc-sysfs", "boot-marker":
	default:
		source = "unknown"
	}
	return filepath.Join("_provisional", source, name), nil
}

type snippet struct {
	Text string  `json:"text"`
	At   float64 `json:"at"`
}
type archiveStatus struct {
	Recent []snippet
	Error  string
	File   string
}
type serialLog struct {
	prefix        string
	root          *os.Root
	mu            sync.Mutex
	directory     string
	file          *os.File
	name, problem string
	lines         []snippet
	pending       []byte
	last          float64
	status        atomic.Pointer[archiveStatus]
}

func (l *serialLog) open(now time.Time) error {
	prefix := l.prefix
	if prefix == "" {
		prefix = "serial"
	}
	path := filepath.Join(l.directory, prefix+"-"+now.Format("20060102")+".log")
	if l.file != nil && l.name == path {
		return nil
	}
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
	if err := l.root.MkdirAll(l.directory, 0750); err != nil {
		return err
	}
	info, e := l.root.Lstat(path)
	if e == nil && !info.Mode().IsRegular() {
		return errors.New("invalid file")
	}
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	f, e := l.root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0640)
	if e != nil {
		return e
	}
	l.file, l.name, l.problem = f, path, ""
	return nil
}
func (l *serialLog) line(buf *bytes.Buffer, raw []byte, clock string) {
	s := scrubLine(cleanLine(raw))
	if s == "" {
		return
	}
	if text := preview(s); text != "" {
		if len(l.lines) == 3 {
			copy(l.lines, l.lines[1:])
			l.lines = l.lines[:2]
		}
		l.lines = append(l.lines, snippet{text, l.last})
	}
	buf.WriteString(clock)
	buf.WriteString(s)
	buf.WriteByte('\n')
}
func (l *serialLog) flush(p []byte, finish bool) {
	now := time.Now()
	if len(p) > 0 {
		l.last = float64(now.UnixNano()) / 1e9
	}
	clock := now.Format("2006-01-02 15:04:05  ")
	var batch bytes.Buffer
	l.pending = append(l.pending, p...)
	remaining := l.pending
	for {
		i := bytes.IndexByte(remaining, '\n')
		if i < 0 {
			break
		}
		l.line(&batch, remaining[:i], clock)
		remaining = remaining[i+1:]
	}
	if len(remaining) > 0 && (finish || len(remaining) > 8192 && utf8.RuneCount(remaining) > 8192) {
		n := len(remaining)
		if !finish {
			i := n - 1
			for i > 0 && i > n-utf8.UTFMax && !utf8.RuneStart(remaining[i]) {
				i--
			}
			if !utf8.FullRune(remaining[i:]) {
				n = i
			}
		}
		l.line(&batch, remaining[:n], clock)
		remaining = remaining[n:]
	}
	l.pending = l.pending[:copy(l.pending, remaining)]
	if batch.Len() > 0 {
		err := l.open(now)
		if err == nil {
			_, err = l.file.Write(batch.Bytes())
		}
		if err != nil {
			// Do not kill capture, stall the device list or leak the archive path.
			l.problem = "serial archive write failed"
			if l.file != nil {
				l.file.Close()
				l.file = nil
			}
		}
	}
	recent := append([]snippet{}, l.lines...)
	if tail := preview(cleanLine(l.pending)); tail != "" {
		recent = append(recent, snippet{tail, l.last})
		if len(recent) > 3 {
			recent = recent[1:]
		}
	}
	l.status.Store(&archiveStatus{recent, l.problem, filepath.Base(l.name)})
}
func (l *serialLog) append(p []byte) { l.mu.Lock(); defer l.mu.Unlock(); l.flush(p, false) }
func (l *serialLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flush(nil, true)
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
}
func (l *serialLog) snapshot() archiveStatus {
	if status := l.status.Load(); status != nil {
		value := *status
		if value.File == "." {
			value.File = ""
		}
		return value
	}
	return archiveStatus{Recent: []snippet{}}
}
