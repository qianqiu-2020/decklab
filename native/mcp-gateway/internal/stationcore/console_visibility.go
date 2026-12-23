//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationshell"
)

// Runtime helpers have a separate bounded receive window. A small terminal
// scrollback must not truncate a full transfer frame or its echoed command.
type internalCapture struct {
	w            *window
	start        int64
	held         bool
	pending      []byte
	begin, end   string
	inside, skip bool
	complete     bool
	prompt       string
	display      strings.Builder
}

var systemMessage = regexp.MustCompile(`\[\s*\d+\.\d{6}\]|Kernel panic|Oops:|BUG: |Linux version |U-Boot(?: SPL)? \d{4}\.\d{2}|\x00sys:`)

func (c console) raw() *window {
	if c.capture != nil {
		return c.capture
	}
	return c.a.stream
}

func (a *attachment) captureFrame(nonce string) *internalCapture {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	p := &internalCapture{w: newWindow(256 << 10), start: a.stream.cursor(), held: a.screen.BeginInternal(), begin: "__SD_B_" + nonce + "__", end: "__SD_E_" + nonce + "__"}
	if a.display.ready() {
		tail := a.display.tail
		p.prompt = string(tail[bytes.LastIndexAny(tail, "\r\n")+1:])
	}
	a.private = p
	return p
}
func (a *attachment) finishFrame(p *internalCapture) {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	if a.private != p {
		return
	}
	a.private = nil
	p.w.close()
	if p.held {
		output := strings.TrimRight(p.display.String(), "\n")
		if p.promptReturned(&a.display) {
			a.screen.EndSerialSetup(output)
		} else {
			a.screen.EndInternal(output)
		}
	}
}

// A single read can contain both the private frame and the next shell
// prompt. Only let the worker retain the actual cursor line when this
// frame ended on a fresh line and the idle prompt has returned unchanged.
func (p *internalCapture) promptReturned(d *serialDisplay) bool {
	return p.complete && p.prompt != "" && !p.skip && string(p.pending) == p.prompt &&
		d.ready() && bytes.HasSuffix(d.tail, []byte(p.end+"\r\n"+p.prompt))
}

func (p *internalCapture) receive(a *attachment, data []byte, off int64) {
	p.w.append(data)
	if p.held {
		a.screen.Feed(data, off, true)
	} else {
		// Alternate screens cannot be checkpointed. Do not paint an encoded frame
		// over the live application, even when the command was refused.
		a.screen.Feed(make([]byte, len(data)), off, false)
	}
	for len(data) > 0 {
		i := bytes.IndexAny(data, "\r\n")
		n := i
		if i < 0 {
			n = len(data)
		}
		if !p.skip {
			if len(p.pending)+n <= 65536 {
				p.pending = append(p.pending, data[:n]...)
			} else {
				p.skip = true
			}
		}
		if i < 0 {
			return
		}
		if !p.skip && len(p.pending) > 0 {
			p.line(a, p.pending)
		}
		p.pending = p.pending[:0]
		p.skip = false
		data = data[i+1:]
	}
}
func (p *internalCapture) line(a *attachment, b []byte) {
	system := systemMessage.FindIndex(b)
	if system != nil {
		b = b[system[0]:]
	}
	line := strings.TrimSpace(stationshell.Clean(b))
	p.complete = false
	switch {
	case line == p.begin:
		p.inside = true
		return
	case line == p.end:
		p.complete = p.inside && string(b) == p.end
		p.inside = false
		return
	case line == "" || strings.Contains(line, "__decklab_transfer") || strings.HasPrefix(line, "__SD_"):
		return
	case system != nil:
		a.banners.observe(append(b[:len(b):len(b)], '\n'))
	case !p.inside:
		return
	case strings.HasPrefix(line, "SD_ERROR=") || strings.HasPrefix(line, "SD_RC=") && line != "SD_RC=0":
		line = "[DeckLab] " + line
	case strings.HasPrefix(line, "SD_") || shellPrompt.MatchString(line):
		return
	}
	line = clipped(line, 4096) + "\n"
	a.log.append([]byte(line))
	if p.display.Len() < 64<<10 {
		p.display.WriteString(line)
	}
	if system != nil && p.held {
		// Never hide a kernel or boot diagnostic until a long command finishes.
		a.screen.EndInternal(strings.TrimRight(p.display.String(), "\n"))
		p.display.Reset()
		p.held = a.screen.BeginInternal()
	}
}
