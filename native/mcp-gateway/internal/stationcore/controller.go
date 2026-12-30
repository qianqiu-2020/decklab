//go:build decklab_registry_slice

package stationcore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/strictjson"
)

const espProvider = "esphome-board"

var controllerID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$")

func fingerprint(s string) string          { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }
func slotDigest(origin, key string) string { return fingerprint(origin + "\x00" + key) }
func espDigest(id string, n int) string    { return slotDigest(espProvider, id+"/"+strconv.Itoa(n)) }
func boundedInt(v any, min, max int) (int, bool) {
	var n int
	var e error
	switch val := v.(type) {
	case json.Number:
		n, e = strconv.Atoi(val.String())
	case int:
		n = val
	default:
		return 0, false
	}
	return n, e == nil && n >= min && n <= max
}

type controllerNumbers map[string]int

func (s *Station) numbersFile() string {
	return s.settingsPath() + ".serial-controller-numbers"
}
func (s *Station) loadNumbers() (controllerNumbers, error) {
	b, e := stationowner.ReadPrivate(s.numbersFile(), 2<<20)
	if errors.Is(e, os.ErrNotExist) {
		return controllerNumbers{}, nil
	}
	bad := problem(409, "串口控制器编号无法读取，请恢复原配置")
	if e != nil {
		return nil, bad
	}
	value, e := strictjson.Decode(b)
	obj, ok := value.(object)
	if e != nil || !ok {
		return nil, bad
	}
	used := map[int]bool{}
	rows := controllerNumbers{}
	for k, v := range obj {
		n, ok := boundedInt(v, 1, 9999)
		if !ok || !controllerID.MatchString(k) || used[n] {
			return nil, bad
		}
		used[n] = true
		rows[k] = n
	}
	return rows, nil
}
func (s *Station) controllerNumber(identity string) int {
	if saved := s.numbers.Load(); saved != nil {
		return (*saved)[identity]
	}
	return 0
}

// Automatic and manual numbering both run under scan. Never write settings
// from the UART reader. Publish a new immutable snapshot only after saving it.
func (s *Station) editNumbers(guard func() error, change func(controllerNumbers) error) error {
	file := s.numbersFile()
	lock, err := stationowner.AcquireFile(file + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	values, err := s.loadNumbers()
	if err != nil {
		return err
	}
	if err = change(values); err != nil {
		return err
	}
	if err = stationowner.ReplacePrivate(file, stationconfig.Canonical(values), func() error {
		if s.degrading() {
			return stationtask.ErrRegistryLost
		}
		return guard()
	}); err != nil {
		return err
	}
	s.numbers.Store(&values)
	return nil
}

func (s *Station) numberNewControllers() {
	saved := s.numbers.Load()
	if saved == nil || len(*saved) >= 9999 {
		return
	}
	counts := map[string]int{}
	var pending []*attachment
	for _, a := range s.ports {
		if a.controller == nil || a.board != nil || a.stopping.Load() {
			continue
		}
		id := a.controller.identity
		counts[id]++
		if a.controllerReady() && (*saved)[id] == 0 && controllerID.MatchString(id) && a.conflict.Load() == nil {
			pending = append(pending, a)
		}
	}
	pending = slices.DeleteFunc(pending, func(a *attachment) bool { return counts[a.controller.identity] != 1 })
	if len(pending) == 0 {
		return
	}
	slices.SortFunc(pending, func(a, b *attachment) int {
		return cmp.Or(cmp.Compare(a.started, b.started), strings.Compare(a.port.Key, b.port.Key))
	})
	// Offline controllers keep their numbers. A busy settings file or a
	// disconnect must not stop collection. Retry on the next healthy scan.
	_ = s.editNumbers(func() error {
		for _, a := range pending {
			if a.stopping.Load() || !stationuart.Attached(s.config.Directory, a.port) {
				return staleWiring()
			}
		}
		return nil
	}, func(values controllerNumbers) error {
		var used [10000]bool
		for _, n := range values {
			used[n] = true
		}
		n := 1
		for _, a := range pending {
			id := a.controller.identity
			if values[id] != 0 {
				continue
			}
			for n < len(used) && used[n] {
				n++
			}
			if n == len(used) {
				break
			}
			values[id] = n
			n++
		}
		return nil
	})
}

type controllerProbe struct {
	// USB evidence is immutable. Only the serial reader updates tail.
	identity          string
	seen, interrupted atomic.Bool
	tail              string
}

func (s *Station) setControllerCandidate(a *attachment, serial string) {
	s.setControllerIdentity(a, stationuart.ControllerIdentity(serial))
}
func (s *Station) setControllerIdentity(a *attachment, id string) {
	p := &controllerProbe{identity: id}
	if id != "" {
		p.seen.Store(s.controllerNumber(id) > 0)
	}
	a.controller = p
}
func (a *attachment) controllerReady() bool {
	return a != nil && a.controller != nil && a.controller.seen.Load()
}
func (a *attachment) preventProbe() {
	if a.controller != nil {
		a.controller.interrupted.Store(true)
	}
}
func (p *controllerProbe) observe(data []byte) {
	if p.seen.Load() {
		return
	}
	tail := p.tail + string(data)
	for {
		line, rest, ok := strings.Cut(tail, "\n")
		if !ok {
			break
		}
		if esphomeboard.IsHelpLine(line) {
			p.seen.Store(true)
			p.tail = ""
			return
		}
		tail = rest
	}
	if len(tail) > 256 {
		tail = "!"
	}
	p.tail = tail
}
func (s *Station) controllerName(identity, fallback string) string {
	if n := s.controllerNumber(identity); n != 0 {
		return fmt.Sprintf("ESPHome #%d", n)
	}
	return fallback
}
func (s *Station) controllerLabel(a *attachment) string {
	// Keep the saved number, but don't display it on two live controllers.
	if id := a.controller.identity; id != "" {
		if _, state := s.controllerStatus(id, ""); state == "duplicate" {
			return "ESPHome · USB 序列号重复 · " + filepath.Base(a.port.Device)
		}
	}
	name := a.attachmentName()
	if name == "" {
		name = "ESPHome · " + filepath.Base(a.port.Device)
	}
	return s.controllerName(a.controller.identity, name)
}
func (s *Station) inspectController(a *attachment) {
	// The console reader is never handed over. An unsolicited help line works
	// even with manual probe preferences. Stop sending as soon as a human or
	// a board operation takes the port, or it shows a login/shell prompt.
	start := time.Now()
	for _, delay := range []time.Duration{300 * time.Millisecond, 2300 * time.Millisecond} {
		timer := time.NewTimer(time.Until(start.Add(delay)))
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-a.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		if !s.askController(a) {
			return
		}
	}
}
func (s *Station) askController(a *attachment) bool {
	if !a.write.TryLock() {
		return false
	}
	defer a.write.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	guard := func(ctx context.Context) error {
		profile := a.profile.Load()
		if ctx.Err() != nil || s.degrading() || a.stopping.Load() || a.controllerReady() || a.controller.interrupted.Load() || a.probeEdited.Load() || a.settings != DefaultSettings() || profile == nil || profile.probe == "manual" || a.input.owner() != nil || a.operation.Load() != nil || !s.current(view{a: a}) || !stationuart.Attached(s.config.Directory, a.port) {
			return errors.New("controller inspection cancelled")
		}
		tail := a.stream.read(ctx, 0, "tail", 4096, 0)
		if autoPrompt.MatchString(stationshell.Clean(tail.Data)) {
			return errors.New("board console")
		}
		return nil
	}
	// Recheck the physical client before an automatic help request. If a
	// Mac driver did not report one, only unsolicited help can identify it.
	if guard(ctx) != nil || !s.currentCallout(ctx, a) {
		return false
	}
	n, e := a.device.Write(ctx, []byte("help\n"), stationuart.WriteGuards{BeforeOpen: guard, BeforeWrite: func(c context.Context, _ int) error { return guard(c) }})
	return e == nil && n == 5
}
