//go:build decklab_registry_slice

// Package stationcore owns the collector's attachments and task authority.
// It is independent of browser sessions and of the agent transport.
package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationuart"
)

// A clean restart can carry an observed connection across versions. Version
// two retains display evidence only. Neither a path nor a label proves identity.
type priorConnection struct {
	Key      string          `json:"by_path"`
	Device   string          `json:"dev"`
	Serial   string          `json:"serial"`
	Identity []uint64        `json:"identity"`
	Callout  string          `json:"mac_callout_instance,omitempty"`
	Previous string          `json:"connection_id,omitempty"` // volatile observation only
	Banner   *banner         `json:"login_banner,omitempty"`
	Screen   json.RawMessage `json:"terminal_snapshot,omitempty"`
	Geometry json.RawMessage `json:"terminal_geometry,omitempty"`
}

// Darwin can recycle the entire stat tuple. Take the additional registration
// from the time the reader was opened, never from a successor at shutdown.
type calloutObserver func(context.Context, []stationuart.Port) map[string]observedCallout

type observedCallout struct {
	instance     string
	usbPath      string
	usbInterface string
	controllerID string
	controller   bool
}

func (a *attachment) priorObservation() priorConnection {
	return priorConnection{Key: a.port.Key, Device: a.port.Device, Serial: a.serial(), Identity: a.port.Identity[:], Callout: a.callout}
}

// Only save observed remote dimensions alongside a complete parser snapshot.
// The parser viewport alone cannot establish the remote terminal size.
func (a *attachment) snapshotGeometry() json.RawMessage {
	if len(a.snapshot) == 0 {
		return nil
	}
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	if a.display.cols == 0 {
		return nil
	}
	raw, _ := json.Marshal(geometry(a.display.cols, a.display.rows))
	return raw
}

func (d *serialDisplay) restoreGeometry(raw json.RawMessage, off int64) {
	var grid struct{ Cols, Rows int }
	if json.Unmarshal(raw, &grid) != nil || grid.Cols < 20 || grid.Cols > 500 || grid.Rows < 2 || grid.Rows > 200 {
		return
	}
	// No previous input authority, idle prompt or setup success is inherited.
	d.cols, d.rows = grid.Cols, grid.Rows
	d.history = []serialGeometry{{off, grid.Cols, grid.Rows}}
}

type restartRecord struct {
	Version     int               `json:"version"`
	Created     *float64          `json:"created"`
	Boot        string            `json:"boot_id"`
	Connections []priorConnection `json:"connections"`
	Tick        *float64          `json:"monotonic,omitempty"`
}

type handoff struct {
	byPath         map[string]priorConnection
	path           string
	file           os.FileInfo
	created, until float64
}

const adoptionSeconds = 120

func epoch() float64 { return float64(time.Now().UnixNano()) / 1e9 }
func sameBoot(saved, current string, windows bool) bool {
	if saved == "" || current == "" {
		return false
	}
	if windows && strings.HasPrefix(saved, "windows:") && strings.HasPrefix(current, "windows:") {
		then, e := strconv.ParseInt(saved[8:], 10, 64)
		now, f := strconv.ParseInt(current[8:], 10, 64)
		return e == nil && f == nil && then > 0 && now > 0 && math.Abs(float64(then-now)) <= 30
	}
	return saved == current
}
func (h *handoff) eligible(now, tick float64) bool {
	return h.file != nil && now >= h.created && now <= h.created+adoptionSeconds && tick >= 0 && tick <= h.until
}
func (h *handoff) match(p stationuart.Port, now, tick float64) (priorConnection, bool) {
	v, ok := h.byPath[p.Key]
	return v, ok && len(v.Identity) == 3 && [3]uint64(v.Identity) == p.Identity && (runtime.GOOS == "windows" || v.Device == p.Device) && h.eligible(now, tick)
}

func readHandoff(path string, now, tick float64, boot string) (handoff, error) {
	empty := handoff{byPath: map[string]priorConnection{}}
	fi, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return empty, nil
	}
	if e != nil || !fi.Mode().IsRegular() {
		return empty, errors.New("invalid collector handoff file")
	}
	f, e := os.Open(path)
	if e != nil {
		return empty, e
	}
	defer f.Close()
	actual, e := f.Stat()
	if e != nil || !os.SameFile(actual, fi) {
		return empty, errors.New("collector handoff replaced")
	}
	raw, e := io.ReadAll(io.LimitReader(f, (64<<20)+1))
	if e != nil {
		return empty, e
	}
	var record restartRecord
	if len(raw) > 64<<20 || json.Unmarshal(raw, &record) != nil || record.Created == nil || *record.Created < 0 || record.Connections == nil || record.Boot == "" || (record.Version != 1 && record.Version != 2) {
		return empty, nil
	}
	h := handoff{path: path, created: *record.Created, byPath: map[string]priorConnection{}}
	serials := map[string]bool{}
	for _, v := range record.Connections {
		if v.Key == "" || v.Serial == "" || v.Device == "" || len(v.Identity) != 3 || h.byPath[v.Key].Key != "" || serials[v.Serial] {
			return empty, nil
		}
		// Only the families recognized by the serial parser are observations.
		// Never let a saved hint select an arbitrary custom login profile or
		// give old evidence a new timestamp when restarting the collector.
		if b := v.Banner; b != nil {
			switch b.Family {
			case "bianbu", "debian", "buildroot", "ubuntu":
				if b.Observed <= 0 || b.Observed > h.created {
					v.Banner = nil
				}
			default:
				v.Banner = nil
			}
		}
		serials[v.Serial] = true
		h.byPath[v.Key] = v
	}
	age := now - h.created
	clock := tick - age
	if record.Tick != nil {
		clock = *record.Tick
	} else {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || bytes.Equal(fields["monotonic"], []byte("null")) {
			clock = -1
		}
	}
	if record.Version == 1 && sameBoot(record.Boot, boot, runtime.GOOS == "windows") && age >= 0 && age <= adoptionSeconds && clock >= 0 && clock <= tick && tick-clock <= adoptionSeconds {
		h.file = fi
		h.until = math.Min(clock, tick-age) + adoptionSeconds
	} else if record.Version == 1 && len(h.byPath) > 0 {
		// Mark stale evidence durably. A future wall clock rollback must not
		// reactivate an expired hint, even if an older collector is installed.
		record.Version = 2
		if e = publishRecord(path, record, fi); e != nil {
			return empty, e
		}
	}
	return h, nil
}
func (h *handoff) check() error {
	if h.file == nil {
		return nil
	}
	current, e := os.Lstat(h.path)
	if e != nil {
		return e
	}
	if !os.SameFile(current, h.file) {
		return errors.New("collector handoff changed during startup")
	}
	return nil
}
func (h *handoff) consume() error {
	if h.file == nil {
		return nil
	}
	if err := h.check(); err != nil {
		return err
	}
	return os.Remove(h.path)
}
func publishRecord(path string, v restartRecord, previous os.FileInfo) error {
	file, e := os.CreateTemp(filepath.Dir(path), ".handoff-*")
	if e != nil {
		return e
	}
	name := file.Name()
	defer os.Remove(name)
	defer file.Close()
	if e = json.NewEncoder(file).Encode(v); e != nil {
		return e
	}
	mode := os.FileMode(0660)
	if runtime.GOOS == "darwin" {
		mode = 0600
	}
	if e = file.Chmod(mode); e != nil {
		return e
	}
	if e = file.Sync(); e != nil {
		return e
	}
	if e = file.Close(); e != nil {
		return e
	}
	if previous != nil {
		current, e := os.Lstat(path)
		if e != nil || !os.SameFile(previous, current) {
			return errors.New("collector handoff replaced during update")
		}
	}
	return os.Rename(name, path)
}
func saveHandoff(path string, connections []priorConnection) error {
	if len(connections) == 0 {
		if _, e := os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
			return e
		}
		connections = []priorConnection{}
	}
	created, stamp := epoch(), uptime()
	return publishRecord(path, restartRecord{1, &created, bootID(), connections, &stamp}, nil)
}

type checkpointState struct {
	saved   time.Time
	readers map[string]string
}

func (s *Station) checkpointEligible(a *attachment) bool {
	return a.board != nil && s.boards[a.serial()] == a.board && text(a.board.info, "identity_status") == "confirmed" &&
		a.portID == "" && a.controller == nil && !a.stopping.Load() && a.lastIdentity.Load() == nil &&
		a.conflict.Load() == nil && !time.Now().Before(a.switchDeadline()) && (s.callouts == nil || a.callout != "")
}

// Called under scan. A crash may prevent Close from writing a handoff.
// Keep only observed attachment identities, never a terminal snapshot, a
// login hint, or a grant. Refresh on tmpfs every scan. On a Mac the file is
// on disk, so save changes immediately and refresh unchanged readers well
// within the original 120-second limit.
func (s *Station) checkpoint() {
	path := s.config.Checkpoint
	if path == "" || s.degrading() {
		return
	}
	created, stamp := epoch(), uptime()
	var records []priorConnection
	for _, a := range s.ports {
		if !s.checkpointEligible(a) || !stationuart.Attached(s.config.Directory, a.port) {
			continue
		}
		r := a.priorObservation()
		r.Previous = a.id
		records = append(records, r)
	}
	if len(records) > 0 {
		var next checkpointState
		if s.callouts != nil {
			next = checkpointState{time.Now(), make(map[string]string, len(records))}
			for _, r := range records {
				next.readers[r.Previous] = r.Serial
			}
			if next.saved.Sub(s.lastCheckpoint.saved) < 30*time.Second && maps.Equal(next.readers, s.lastCheckpoint.readers) {
				return
			}
		}
		raw, err := json.Marshal(restartRecord{1, &created, bootID(), records, &stamp})
		if err == nil && stationowner.ReplacePrivate(path, raw, nil) == nil {
			s.lastCheckpoint = next
			return
		}
	}
	s.lastCheckpoint = checkpointState{}
	_ = os.Remove(path)
}
