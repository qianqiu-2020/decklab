//go:build decklab_registry_slice

package stationdemo

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationtransfer"
)

// Each staged upload is bound to the transfer's random ownership cookie.
// The real transfer layer enforces ordering, limits and the client digest.
type upload struct {
	target  string
	replace bool
	data    []byte
}

const maxFile = 64 << 20

var owner = regexp.MustCompile(`"\$owner" = ([a-f0-9]{24}) \]`)
var offset = regexp.MustCompile("\\)\" = ([0-9]+) \\]; then printf %s '([A-Za-z0-9+/=]+)'")
var digest = regexp.MustCompile("\"\\$size\" = ([0-9]+) \\] && \\[ .* = ([0-9a-f]{64}) \\]")
var skip = regexp.MustCompile(" bs=10240 skip=([0-9]+) count=1")

func (b *Board) stage(script string) (string, *upload) {
	if m := owner.FindStringSubmatch(script); m != nil {
		return m[1], b.staged[m[1]]
	}
	return "", nil
}
func (b *Board) transfer(script string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	// The simulator supports the full serial toolset. Only decode the
	// operation following the capability probe, never evaluate a script.
	if strings.HasPrefix(script, "(\nexport LC_ALL=C\n") {
		script = strings.TrimSuffix(script, "\n) 2>/dev/null")
		script = script[strings.LastIndexByte(script, '\n')+1:]
	}
	w, valid := split(script)
	if !valid || len(w) < 6 {
		return "SD_ERROR=unsupported\n"
	}
	switch {
	case strings.HasPrefix(script, "umask 077; if [ "):
		path := w[5]
		replace := w[4] == "-d"
		if _, ok := b.files[path]; ok && !replace {
			return "SD_ERROR=exists\n"
		}
		_, tail, _ := strings.Cut(script, `; printf '%s\n' `)
		id, _, _ := strings.Cut(tail, " > ")
		if len(id) != 24 || len(b.staged) >= 64 {
			return "SD_ERROR=create\n"
		}
		b.staged[id] = &upload{target: path, replace: replace}
		return "SD_OK=1\nSD_GZIP=1\nSD_WRITE=base64\nSD_HASH=board\n"
	case strings.HasPrefix(script, "if [ -f ") || strings.HasPrefix(script, "size=$(wc -c < "):
		data, ok := b.files[w[3]]
		if strings.HasPrefix(script, "size=") {
			data, ok = b.files[strings.TrimSuffix(w[3], ")")]
		}
		if !ok {
			return "SD_ERROR=unreadable\n"
		}
		if m := skip.FindStringSubmatch(script); m != nil {
			n, e := strconv.ParseUint(m[1], 10, 32)
			if e != nil || n*stationtransfer.Chunk >= uint64(len(data)) {
				return "SD_ERROR=missing\n"
			}
			start := int(n) * stationtransfer.Chunk
			data = data[start:min(len(data), start+stationtransfer.Chunk)]
			if strings.Contains(script, "| gzip -c |") {
				var packed bytes.Buffer
				z := gzip.NewWriter(&packed)
				z.Write(data)
				z.Close()
				data = packed.Bytes()
			}
			return "SD_DATA=" + base64.StdEncoding.EncodeToString(data) + "\n"
		}
		return fmt.Sprintf("SD_SIZE=%d\nSD_SHA=%x\nSD_GZIP=1\nSD_READ=base64\nSD_HASH=board\n", len(data), sha256.Sum256(data))
	}
	id, u := b.stage(script)
	if u == nil {
		return "SD_ERROR=stage\n"
	}
	switch {
	case strings.HasPrefix(script, "if ! { "):
		m := digest.FindStringSubmatch(script)
		if m == nil || m[1] != strconv.Itoa(len(u.data)) || m[2] != fmt.Sprintf("%x", sha256.Sum256(u.data)) {
			return "SD_ERROR=checksum\n"
		}
		if _, ok := b.files[u.target]; ok && !u.replace {
			return "SD_ERROR=exists\n"
		}
		b.files[u.target] = u.data
		delete(b.staged, id)
		return "SD_OK=1\n"
	case strings.Contains(script, "; then rm -f -- "):
		delete(b.staged, id)
		return "SD_OK=1\n"
	case strings.Contains(script, "| base64 -d"):
		m := offset.FindStringSubmatch(script)
		if m == nil || m[1] != strconv.Itoa(len(u.data)) {
			return "SD_ERROR=stage\n"
		}
		data, e := base64.StdEncoding.DecodeString(m[2])
		if e == nil && strings.Contains(script, "| gzip -d") {
			reader, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return "SD_ERROR=stage\n"
			}
			data, e = io.ReadAll(io.LimitReader(reader, stationtransfer.Batch+1))
			reader.Close()
		}
		if e != nil || len(data) > stationtransfer.Batch || len(u.data)+len(data) > maxFile {
			return "SD_ERROR=stage\n"
		}
		u.data = append(u.data, data...)
		return fmt.Sprintf("SD_RC=0\nSD_SIZE=%d\n", len(u.data))
	}
	return "SD_ERROR=unsupported\n"
}

func (b *Board) pipe(script string, in io.Reader, out io.Writer) (int, error) {
	switch {
	case strings.HasPrefix(script, "test -f "):
		w, ok := split(script)
		if !ok || len(w) < 3 {
			return 1, nil
		}
		b.mu.Lock()
		data, found := b.files[w[2]]
		b.mu.Unlock()
		if !found {
			return 1, nil
		}
		_, err := out.Write(data)
		return 0, err
	case strings.HasPrefix(script, "umask 077; [ ") && in != nil:
		data, err := io.ReadAll(io.LimitReader(in, maxFile+1))
		if err != nil || len(data) > maxFile {
			return 1, err
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		_, u := b.stage(script)
		if u == nil {
			return 1, nil
		}
		u.data = data
		return 0, nil
	}
	_, err := io.WriteString(out, b.transfer(script))
	return 0, err
}
