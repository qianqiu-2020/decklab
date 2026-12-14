// Built into the installer's local import helper only.
package flashplan

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/klauspost/pgzip"
)

// Set by the component build. One process handles exactly one request.
var DecoderSHA256 string
var ImportDecoder string

func localGzip(input io.Reader, a *Artifact) (io.ReadCloser, error) {
	if strings.HasSuffix(strings.ToLower(a.Name), ".tar.gz") {
		if r := startDecoder(input); r != nil {
			ImportDecoder = "rapidgzip"
			return r, nil
		}
	}
	ImportDecoder = "pgzip"
	return pgzip.NewReaderN(input, 1<<20, 4)
}

func startDecoder(input io.Reader) *localDecoder {
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) || len(DecoderSHA256) != 64 {
		return nil
	}
	path := filepath.Join(filepath.Dir(exe), "decklab-rapidgzip")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil || hex.EncodeToString(h.Sum(nil)) != DecoderSHA256 {
		return nil
	}
	cmd := exec.Command(path)
	cmd.Env = []string{"MALLOC_ARENA_MAX=1", "LC_ALL=C"}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil
	}
	if err = cmd.Start(); err != nil {
		return nil
	}
	// No input is consumed unless the child confirms its hard memory cap.
	var ready [6]byte
	if _, err = io.ReadFull(out, ready[:]); err != nil || string(ready[:]) != "DLRG1\n" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil
	}
	r := &localDecoder{cmd: cmd, output: out, inputDone: make(chan error, 1)}
	go func() {
		_, err := io.CopyBuffer(in, io.TeeReader(input, &r.tail), make([]byte, 256<<10))
		in.Close()
		r.inputDone <- err
	}()
	return r
}

// rapidgzip may return success on a cut stream. Check the single gzip
// member's CRC and ISIZE independently, including bytes after tar EOF.
type gzipTrailer struct {
	data [8]byte
	size int64
}

func (w *gzipTrailer) Write(p []byte) (int, error) {
	w.size += int64(len(p))
	if len(p) >= 8 {
		copy(w.data[:], p[len(p)-8:])
	} else {
		copy(w.data[:], w.data[len(p):])
		copy(w.data[8-len(p):], p)
	}
	return len(p), nil
}

type localDecoder struct {
	cmd       *exec.Cmd
	output    io.ReadCloser
	inputDone chan error
	tail      gzipTrailer
	sum       uint32
	size      int64
	done      bool
	err       error
}

func (r *localDecoder) Read(p []byte) (int, error) {
	if r.done {
		if r.err != nil {
			return 0, r.err
		}
		return 0, io.EOF
	}
	n, err := r.output.Read(p)
	r.sum = crc32.Update(r.sum, crc32.IEEETable, p[:n])
	r.size += int64(n)
	if err != nil {
		r.finish(err)
		if r.err != nil {
			return n, r.err
		}
	}
	return n, err
}

func (r *localDecoder) Close() error {
	if !r.done {
		r.finish(io.ErrClosedPipe)
	}
	return r.err
}

func (r *localDecoder) finish(reason error) {
	r.done = true
	if reason != io.EOF {
		_ = r.cmd.Process.Kill()
	}
	waitErr := r.cmd.Wait()
	sourceErr := <-r.inputDone
	switch {
	case reason != io.EOF:
		r.err = reason
	case waitErr != nil:
		r.err = errors.Join(fmt.Errorf("rapidgzip failed: %w", waitErr), sourceErr)
	case sourceErr != nil:
		r.err = fmt.Errorf("image input: %w", sourceErr)
	case r.tail.size < 18 || r.size == 0 ||
		binary.LittleEndian.Uint32(r.tail.data[:4]) != r.sum ||
		binary.LittleEndian.Uint32(r.tail.data[4:]) != uint32(r.size):
		r.err = errors.New("gzip checksum or size mismatch")
	}
}
