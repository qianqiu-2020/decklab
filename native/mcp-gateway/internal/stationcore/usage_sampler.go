//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"maps"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationusb"
)

type usagePin struct {
	connection, address, boot, keys string
}

func (p usagePin) matches(v view) bool {
	return p.keys != "" && p.address != "" && v.live() && v.b != nil && p.connection == v.connection() && p.address == sshAddress(v.sshInfo())
}

type usageReading struct {
	sample *liveUsage
	pin    usagePin
}

// The sampler gets one listing and one command per transport. Only observations
// accepted by the normal wiring checks are promoted to a board.
type usageBatch struct {
	serials  []string
	observed map[string]usageReading
	accepted map[string]usageReading
}

func (b *usageBatch) client(c *stationadb.Client) *stationadb.Client {
	if b == nil || c.Usage == nil {
		return c
	}
	probe := *c
	probe.Identify = func(ctx context.Context, id string) (stationadb.Device, error) {
		d, raw, e := c.Usage(ctx, id, b.serials)
		if e == nil {
			sample, keys := parseUsage(raw, "adb", epoch())
			b.observed[id] = usageReading{sample, usagePin{boot: d.BootID, keys: keys}}
		}
		return d, e
	}
	return &probe
}

func (b *usageBatch) accept(v view, d stationadb.Device) {
	if b == nil {
		return
	}
	reading, ok := b.observed[d.Transport]
	if !ok || reading.pin.boot != d.BootID {
		return
	}
	if reading.sample != nil {
		o := &reading.sample.observation
		o.boot, o.port, o.generation = d.BootID, d.Port, d.Generation
	}
	reading.pin.connection, reading.pin.address = v.connection(), sshAddress(v.sshInfo())
	b.accepted[v.serial()] = reading
}

func (s *Station) startUsage(parent context.Context) {
	s.workers.Go(func() {
		ctx, cancel := context.WithCancel(parent)
		stop := context.AfterFunc(s.ctx, cancel)
		defer stop()
		defer cancel()
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		var prune, next time.Time
		pins := map[string]usagePin{}
		for ctx.Err() == nil {
			now := time.Now()
			if !s.degrading() {
				if !now.Before(prune) {
					cutoff := epoch() - usageWeek
					if _, e := s.registry.Usage(ctx, stationtask.UsageRequest{Action: "prune", Cutoff: &cutoff}); e == nil {
						prune = now.Add(time.Hour)
					} else {
						prune = now.Add(time.Minute)
					}
				}
				rows, _ := s.views()
				live := map[string]view{}
				for _, v := range rows {
					if v.live() && v.serial() != "" {
						live[v.serial()] = v
					}
				}
				s.restoreUsage(ctx, live)
				for sn, p := range pins {
					if !p.matches(live[sn]) {
						delete(pins, sn)
					}
				}
				// As in the original collector, Windows can display and expire history
				// but does not originate automatic board samples.
				if !s.config.simulated && len(live) > 0 && !now.Before(next) &&
					(runtime.GOOS == "linux" || runtime.GOOS == "darwin" && s.config.ADB.Ready()) {
					next = now.Add(usageInterval * time.Second)
					devices := map[string]stationusb.Instance{}
					if runtime.GOOS == "darwin" {
						devices = s.directoryUSB(ctx).adb
					} else if s.config.ADB != nil && s.config.ADB.Usage != nil {
						entries, _ := os.ReadDir("/sys/bus/usb/devices")
						for _, entry := range entries {
							if path := entry.Name(); stationusb.ADBInterface(path) {
								if generation, _ := stationusb.Device(path); generation.Known() {
									devices[path] = generation
								}
							}
						}
					}
					pins = s.collectUsage(ctx, rows, live, devices, pins)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
}

// UsageCommand reads counters and host keys only for the supplied serials.
// Never include a reserved board or probe its known USB attachment. Release
// the batch before starting any per-board SSH or console fallbacks.
func (s *Station) sampleADB(ctx context.Context, rows []view, live map[string]view, devices map[string]stationusb.Instance, batch *usageBatch) {
	if len(devices) == 0 || !s.config.ADB.Ready() {
		return
	}
	if s.links != nil {
		devices = maps.Clone(devices)
	}
	for sn, v := range live {
		if s.links != nil {
			release, err := s.borrowTransport(ctx, v, "adb")
			if err != nil {
				if d := v.a.verifiedADB.Load(); d != nil && d.Serial == sn && d.Generation.Known() && devices[d.Port] == d.Generation {
					delete(devices, d.Port)
				}
				continue
			}
			defer release()
		}
		batch.serials = append(batch.serials, sn)
	}
	if len(batch.serials) > 0 {
		s.discoverADBWith(ctx, rows, devices, batch)
	}
}

// Only this worker and its bounded fallback jobs ever see the public keys.
// It joins all jobs before starting another pass or returning at shutdown.
func (s *Station) collectUsage(ctx context.Context, rows []view, live map[string]view, devices map[string]stationusb.Instance, pins map[string]usagePin) map[string]usagePin {
	batch := &usageBatch{observed: map[string]usageReading{}, accepted: map[string]usageReading{}}
	s.sampleADB(ctx, rows, live, devices, batch)
	next := map[string]usagePin{}
	var mu sync.Mutex
	var group sync.WaitGroup
	slots := make(chan struct{}, 4)
	for sn, v := range live {
		if ctx.Err() != nil || s.degrading() {
			break
		}
		slots <- struct{}{}
		group.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() != nil || s.checkADBBoard(ctx, v) != nil {
				return
			}
			reading, seen := batch.accepted[sn]
			if !seen {
				reading.pin = pins[sn]
			}
			if reading.sample == nil {
				reading = s.usageFallback(ctx, v, reading.pin)
			}
			if ctx.Err() != nil || s.checkADBBoard(ctx, v) != nil {
				return
			}
			if reading.pin.matches(v) {
				mu.Lock()
				next[sn] = reading.pin
				mu.Unlock()
			}
			if sample := reading.sample; sample != nil {
				sample.observation.serial = sn
				v.a.observation.Store(&sample.observation)
				if sample.CPU != nil || sample.Memory != nil || sample.Disk != nil {
					s.recordUsage(ctx, sn, sample.usageSample)
				}
			}
		})
	}
	group.Wait()
	return next
}

func (s *Station) usageFallback(ctx context.Context, v view, pin usagePin) usageReading {
	if !pin.matches(v) {
		pin = usagePin{}
	}
	if sample := s.usageSSH(ctx, v, pin); sample != nil {
		return usageReading{sample, pin}
	}
	if ctx.Err() != nil || s.checkADBBoard(ctx, v) != nil {
		return usageReading{}
	}
	reading := s.usageSerial(ctx, v)
	if !reading.pin.matches(v) {
		reading.pin = pin
	} else if reading.pin != pin {
		if sample := s.usageSSH(ctx, v, reading.pin); sample != nil {
			reading.sample = sample
		}
	}
	return reading
}

func (s *Station) usageSSH(parent context.Context, v view, pin usagePin) *liveUsage {
	if !pin.matches(v) || s.config.OpenSSH == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	login, e := s.boardLogin(ctx, v, nil)
	if e != nil || login.Address != pin.address || s.checkADBBoard(ctx, v) != nil {
		return nil
	}
	release, e := s.borrowTransport(ctx, v, "ssh")
	if e != nil {
		return nil
	}
	defer release()
	ch, e := s.config.OpenSSH(ctx, login, pin.keys)
	if e != nil {
		return nil
	}
	defer ch.Close()
	if s.checkADBBoard(ctx, v) != nil {
		return nil
	}
	raw, e := stationadb.SSHUsage(ctx, ch, v.serial(), pin.boot)
	if e != nil {
		return nil
	}
	d, e := stationadb.ParseIdentity(raw)
	if e != nil || d.Serial != v.serial() || d.BootID != pin.boot {
		return nil
	}
	sample, _ := parseUsage(raw, "ssh", epoch())
	return sample
}

func (s *Station) usageSerial(ctx context.Context, v view) usageReading {
	if !v.live() || v.a.status() != nil || v.a.capturePaused() || !s.config.Settings.BeginWrite() {
		return usageReading{}
	}
	defer s.config.Settings.EndWrite()
	address := sshAddress(v.sshInfo())
	// Reuse the existing reader and idle-shell gate. No newline discovery,
	// login, ownership claim, interrupt, or retry is permitted here.
	j := job{s: s, r: request{ctx: ctx, actor: "service"}, ctx: ctx, target: v, kind: "board-usage"}
	script := stationadb.UsageCommand([]string{v.serial()}, "", address != "")
	output, e := j.idleCommand("(\n"+script+"\n) 2>/dev/null | sed 's/^/SD_USAGE_/'", func() error {
		// idleCommand holds the writer mutex. Leave the terminal available
		// between interactive commands, even when the prompt has returned.
		if time.Since(v.a.lastTerminalInput) < 10*time.Second || len(v.a.commands) != 0 ||
			v.a.capturePaused() || v.a.status() != nil {
			return problem(423, "serial input busy")
		}
		return s.checkADBBoard(ctx, v)
	})
	if e != nil {
		return usageReading{}
	}
	var data strings.Builder
	for line := range strings.SplitSeq(output, "\n") {
		if value, ok := strings.CutPrefix(line, "SD_USAGE_"); ok {
			data.WriteString(value)
			data.WriteByte('\n')
		}
	}
	raw := data.String()
	d, e := stationadb.ParseIdentity(raw)
	if e != nil || d.Serial != v.serial() {
		return usageReading{}
	}
	sample, keys := parseUsage(raw, "serial", epoch())
	return usageReading{sample, usagePin{v.connection(), address, d.BootID, keys}}
}
