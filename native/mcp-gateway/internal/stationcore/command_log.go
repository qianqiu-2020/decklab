//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

// Keep the normal command receipt small. Only a command with a validated
// TitanX origin needs a live tail and a replayable copy beyond its preview.
const (
	commandLogLimit = 8 << 20
	commandPageSize = 64 << 10
)

type commandLog struct{ stdout, stderr commandStream }
type commandStream struct {
	mu         sync.Mutex
	data       []byte
	incomplete bool
}

func (s *commandStream) append(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Allow one private transport trailer in addition to the output limit.
	n := min(len(p), commandLogLimit+128-len(s.data))
	s.data = append(s.data, p[:n]...)
	s.incomplete = s.incomplete || n != len(p)
}

func (s *commandStream) trim(size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = s.data[:min(int64(len(s.data)), size)]
}

func (s *commandStream) live(offset int64, stdout bool) object {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.data
	// An ADB or SSH exit trailer may arrive in several writes. Withhold a
	// trailing record separator until receipt() strips the verified frame.
	if stdout {
		if i := bytes.LastIndexByte(b[max(0, len(b)-128):], 0x1e); i >= 0 {
			b = b[:max(0, len(b)-128)+i]
		}
	}
	b = b[:min(len(b), commandLogLimit)]
	start := min(int64(len(b)), offset)
	end := min(int64(len(b)), start+commandPageSize)
	return commandPage(offset, bytes.Clone(b[start:end]), end < int64(len(b)), false)
}

// Only inspect complete lines inside the nonce-specific reply. The last
// newline may be part of the exit delimiter. Reuse the sole UART reader.
func (l *commandLog) serialObserver(exitNonce string) func([]byte, string) {
	pos, started, newline := 0, false, false
	stop := "__DECKLAB_SERIAL_RC_" + exitNonce + "__:"
	return func(raw []byte, nonce string) {
		for pos < len(raw) {
			i := bytes.IndexByte(raw[pos:], '\n')
			if i < 0 {
				return
			}
			line := strings.TrimSuffix(stationshell.Clean(raw[pos:pos+i+1]), "\n")
			pos += i + 1
			if !started {
				started = line == "__SD_B_"+nonce+"__"
				continue
			}
			if strings.HasPrefix(line, stop) || line == "__SD_E_"+nonce+"__" {
				started = false
				continue
			}
			if newline {
				l.stdout.append([]byte{'\n'})
			}
			l.stdout.append([]byte(line))
			newline = true
		}
	}
}

func (s *commandStream) completeSerial(data string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.HasPrefix(data, string(s.data)) {
		s.incomplete = true
	}
	s.data = []byte(data[:min(len(data), commandLogLimit+1)])
}

// The transport has stopped writing. Do not hold the stream or job pool lock
// during disk I/O. Failure to store output cannot change a board exit code.
func (l *commandLog) seal(j *job, receipt object) {
	for name, s := range map[string]*commandStream{"stdout": &l.stdout, "stderr": &l.stderr} {
		if s.incomplete || len(s.data) > commandLogLimit {
			receipt[name+"_incomplete"] = true
			continue
		}
		if len(s.data) <= 4096 && utf8.Valid(s.data) {
			continue
		}
		id, e := j.sealCaseContent(bytes.NewReader(s.data), name+".log", int64(len(s.data)))
		if e != nil {
			receipt[name+"_incomplete"] = true
			continue
		}
		receipt[name+"_artifact_id"] = id
	}
}

func commandPage(offset int64, data []byte, more, incomplete bool) object {
	if data == nil {
		data = []byte{}
	}
	return object{"offset": offset, "data": data, "more": more, "incomplete": incomplete}
}

func (s *Station) taskOutput(r request, t *stationtask.TaskReceipt) (object, error) {
	if t == nil || !r.owner && t.Actor != r.actor || len(t.Targets) != 1 {
		return nil, problem(404, "task not found")
	}
	key := map[string]string{"adb-command": "adb_receipt", "ssh-command": "ssh_receipt", "serial-command": "serial_receipt"}[t.Kind]
	if key == "" {
		return nil, problem(400, "expected a board command")
	}
	receipt := child(decodeCase(t.Result), key)
	live := t.State == "running" || t.State == "queued"
	// A cancelled queue entry or an older pre-dispatch failure can have
	// no command receipt. Return the authorized task without exposing any
	// stream bytes. A nonzero cursor cannot be satisfied by an empty log.
	notStarted := !live && receipt == nil && string(t.Outcome) == `"not-issued"`
	s.jobs.mu.Lock()
	j := s.jobs.active[t.ID]
	s.jobs.mu.Unlock()
	result := object{}
	for _, name := range []string{"stdout", "stderr"} {
		offset, e := number(r.q.Get(name+"_offset"), 0, 0, commandLogLimit)
		if e != nil {
			return nil, problem(400, "invalid command output offset")
		}
		if notStarted {
			result[name] = commandPage(offset, nil, false, offset != 0)
			continue
		}
		if hiddenCommand(receipt) && receipt["titanx"] != nil {
			result[name] = commandPage(offset, nil, false, false)
			continue
		}
		if live {
			result[name] = commandPage(offset, nil, false, false)
			if j != nil && j.commandLog != nil && receipt["titanx"] != nil {
				stream := &j.commandLog.stdout
				if name == "stderr" {
					stream = &j.commandLog.stderr
				}
				result[name] = stream.live(offset, name == "stdout")
			}
			continue
		}
		if receipt["titanx"] == nil {
			return nil, problem(404, "command output unavailable")
		}
		result[name] = s.savedCommandPage(r, t, receipt, name, offset)
	}
	return result, nil
}

func (s *Station) savedCommandPage(r request, t *stationtask.TaskReceipt, receipt object, name string, offset int64) object {
	missing := commandPage(offset, nil, false, true)
	if id := text(receipt, name+"_artifact_id"); id != "" {
		serial := t.Targets[0].Serial
		owner := stationartifact.Owner{Actor: r.actor, Serial: &serial}
		rec, file, e := s.artifacts.Read(r.ctx, id, owner, "")
		if e != nil {
			return missing
		}
		defer file.Close()
		bound := caseArtifact(rec, t.ID, serial) || t.CommandSessionID != "" && caseArtifact(rec, t.CommandSessionID, serial)
		if !bound || rec.Actor != t.Actor || rec.Name != t.ID+"-"+name+".log" || rec.Size > commandLogLimit || offset > rec.Size {
			return missing
		}
		b := make([]byte, min(rec.Size-offset, commandPageSize))
		if _, e := io.ReadFull(io.NewSectionReader(file, offset, int64(len(b))), b); e != nil {
			return missing
		}
		return commandPage(offset, b, offset+int64(len(b)) < rec.Size, false)
	}
	data := text(receipt, name)
	if offset > int64(len(data)) {
		return missing
	}
	skipped, e := intField(receipt, name+"_truncated_bytes", 0, 0, 1<<62)
	return commandPage(offset, []byte(data[offset:]), false, e != nil || skipped != 0 || receipt[name+"_incomplete"] == true)
}
