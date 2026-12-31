//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationlog"
)

type archivePreview struct {
	until time.Time
	lines []object
}

// A recent capture always takes precedence. Raw agent and connection-only
// requests never read a board archive to fill a device-directory preview.
func (s *Station) serialDirectory(r request) object {
	result := s.inventory(r.ctx, r.owner, r.connection != "")
	if s.links != nil {
		s.addDeviceLinks(r, result)
	}
	if r.owner && r.q.Get("desktop_access") == "1" {
		s.describeDesktopAccess(result["devices"].([]object))
	}
	if r.owner && r.q.Get("session_activity") == "1" {
		s.describeSessionActivity(r.ctx, result["devices"].([]object))
	}
	if r.actor != "web" || r.connection != "" || s.logs == nil {
		return result
	}
	for _, row := range result["devices"].([]object) {
		current, _ := row["recent_output"].([]snippet)
		serial := text(row, "serial")
		if len(current) > 0 || serial == "" {
			continue
		}
		s.mu.RLock()
		b := s.boards[serial]
		s.mu.RUnlock()
		if b == nil {
			continue
		}
		cached := b.preview.Load()
		if cached == nil || time.Now().After(cached.until) {
			cached = &archivePreview{time.Now().Add(30 * time.Second), archiveTail(s.logs, b.archive)}
			b.preview.Store(cached)
		}
		if len(cached.lines) > 0 {
			row["recent_output"] = cached.lines
		}
	}
	return result
}

// Relocated UART archives can carry old connection prefixes. Legacy SSH and
// ADB names can also start with serial-, so check the stream kind separately.
var serialArchiveName = regexp.MustCompile(`^(?:[0-9a-f]{12}(?:[0-9a-f]{12})?-)*serial-(?:.+-)?[0-9]{8}\.log$`)

func archiveTail(root *os.Root, directory string) []object {
	dir, err := stationlog.Directory(root, directory)
	if err != nil {
		return nil
	}
	defer dir.Close()
	files, err := stationlog.Files(dir)
	if err != nil {
		return nil
	}
	var output []object
	count := 0
	for _, file := range files {
		if file.Kind != "serial" || !serialArchiveName.MatchString(file.Name) {
			continue
		}
		count++
		if count > 4 {
			break
		}
		f, e := file.Open(dir)
		if e != nil {
			continue
		}
		start := max(0, file.Size-(16<<10))
		data := make([]byte, file.Size-start)
		_, e = f.ReadAt(data, start)
		f.Close()
		if e != nil {
			continue
		}
		lines := bytes.Split(data, []byte{'\n'})
		if start != 0 {
			lines = lines[1:]
		}
		for i := len(lines) - 1; i >= 0; i-- {
			line := lines[i]
			if len(line) <= 21 || string(line[19:21]) != "  " {
				continue
			}
			at, e := time.ParseInLocation(time.DateTime, string(line[:19]), time.Local)
			if e != nil {
				continue
			}
			text := preview(cleanLine(line[21:]))
			if text == "" || strings.HasPrefix(text, "*** ") && strings.HasSuffix(text, " ***") {
				continue
			}
			output = append(output, object{"text": text, "at": at.Unix(), "archived": true})
			if len(output) == 3 {
				slices.Reverse(output)
				return output
			}
		}
	}
	slices.Reverse(output)
	return output
}

var usbInterface = regexp.MustCompile(`^([0-9]+-[0-9]+(?:\.[0-9]+)*):[0-9]+\.[0-9]+$`)
var usbDeviceNumber = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

// This is a passive sysfs/udev lookup. Never open a UART or rebind a driver.
func usbSerialWarnings(sysUSB, udev string) []object {
	result := []object{}
	if runtime.GOOS != "linux" {
		return result
	}
	entries, _ := os.ReadDir(sysUSB)
	for _, entry := range entries {
		match := usbInterface.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		raw, e := os.ReadFile(filepath.Join(sysUSB, entry.Name(), "uevent"))
		if e != nil {
			continue
		}
		driver, chip := "", ""
		for line := range strings.SplitSeq(string(raw), "\n") {
			key, value, _ := strings.Cut(line, "=")
			switch key {
			case "DRIVER":
				driver = value
			case "PRODUCT":
				if i := strings.LastIndexByte(value, '/'); i > 0 {
					switch value[:i] {
					case "1a86/7523":
						chip = "CH340"
					case "403/6001":
						chip = "FTDI FT232"
					}
				}
			}
		}
		if chip == "" || driver != "" && driver != "usbfs" {
			continue
		}
		number, e := os.ReadFile(filepath.Join(sysUSB, match[1], "dev"))
		dev := strings.TrimSpace(string(number))
		if e != nil || !usbDeviceNumber.MatchString(dev) {
			continue
		}
		properties, _ := os.ReadFile(filepath.Join(udev, "c"+dev))
		rule := false
		for line := range strings.SplitSeq(string(properties), "\n") {
			if strings.HasPrefix(line, "E:BRLTTY_BRAILLE_DRIVER=") {
				rule = true
				break
			}
		}
		result = append(result, object{"port": match[1], "chip": chip, "brltty_rule": rule})
	}
	return result
}
