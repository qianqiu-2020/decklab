// This file is added to the executor package only by the offline test overlay.
// No workstation command, HTTP request or environment variable enables it.
package flashplan

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/klauspost/pgzip"
)

const (
	decoderBytes = 768 << 20
	trialQueue   = 256 << 20
	// Leave 1 GiB for HTTP, live runs, downstream buffers and the Go heap.
	trialBudget = decoderBytes + trialQueue + (1 << 30)
)

var trial struct {
	mode, binary, binarySHA, archiveSHA, group string
	process                                    *os.ProcessState
}

func openImportReader(input io.Reader, a *Artifact) (io.ReadCloser, error) {
	if strings.HasSuffix(strings.ToLower(a.Name), ".tar.gz") {
		if r := startNative(input, a.SHA256, nil); r != nil {
			return r, nil
		}
	}
	return pgzip.NewReaderN(input, 1<<20, 4)
}

func (s *streamSource) openURLReader(input io.Reader, sha string) (io.ReadCloser, error) {
	if s.limit >= trialBudget && trial.mode == "pipe" {
		if r := startNative(input, sha, s.cancel); r != nil {
			if !s.budget.acquire(s.limit - trialQueue) {
				r.Close()
				return nil, errors.New("stream stopped")
			}
			s.limit = trialQueue
			return r, nil
		}
	}
	return pgzip.NewReaderN(input, 4<<20, 8)
}

// The pilot accepts only an explicitly pinned single-member gzip. Some cut
// streams make the native CLI exit zero despite --verify. Check the last
// eight input bytes against the entire decoded stream, including tar padding.
type trialTrailer struct {
	footer [8]byte
	size   int64
}

func (w *trialTrailer) Write(b []byte) (int, error) {
	w.size += int64(len(b))
	if len(b) >= 8 {
		copy(w.footer[:], b[len(b)-8:])
	} else {
		copy(w.footer[:], w.footer[len(b):])
		copy(w.footer[8-len(b):], b)
	}
	return len(b), nil
}

type nativeReader struct {
	cmd       *exec.Cmd
	output    io.ReadCloser
	abort     func()
	inputDone chan error
	trailer   trialTrailer
	count     int64
	sum       uint32
	finished  bool
	err       error
}

func startNative(input io.Reader, sha string, abort func()) *nativeReader {
	if (trial.mode != "pipe" && trial.mode != "file") || len(trial.archiveSHA) != 64 || trial.archiveSHA != sha {
		return nil
	}
	group := decoderGroup()
	if group == nil {
		return nil
	}
	defer group.Close()
	helper := pinnedBinary()
	if helper == nil {
		return nil
	}
	defer helper.Close()
	return launchDecoder(input, abort, group, helper)
}

func decoderGroup() *os.File {
	if !strings.HasPrefix(trial.group, "/sys/fs/cgroup/") || filepath.Clean(trial.group) != trial.group {
		return nil
	}
	group, err := os.Open(trial.group)
	if err != nil {
		return nil
	}
	capBytes, e1 := os.ReadFile(filepath.Join(trial.group, "memory.max"))
	swap, e2 := os.ReadFile(filepath.Join(trial.group, "memory.swap.max"))
	if e1 != nil || e2 != nil || strings.TrimSpace(string(capBytes)) != fmt.Sprint(decoderBytes) || strings.TrimSpace(string(swap)) != "0" {
		group.Close()
		return nil
	}
	return group
}

func pinnedBinary() *os.File {
	// Share one native slot per helper inode, including concurrent imports.
	helper, err := os.OpenFile(trial.binary, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	fi, err := helper.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0111 == 0 || syscall.Flock(int(helper.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		helper.Close()
		return nil
	}
	h := sha256.New()
	if _, err = io.Copy(h, helper); err != nil || fmt.Sprintf("%x", h.Sum(nil)) != trial.binarySHA {
		helper.Close()
		return nil
	}
	return helper
}

func launchDecoder(input io.Reader, abort func(), group, helper *os.File) *nativeReader {
	var err error
	// Execute the very same descriptor that was hashed, without PATH lookup.
	cmd := exec.Command("/proc/self/fd/3", "-dcf", "--verify", "-P", "4", "--chunk-size", "1024")
	cmd.ExtraFiles = []*os.File{helper}
	cmd.Env = []string{"LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd()), Pdeathsig: syscall.SIGKILL}
	r := &nativeReader{cmd: cmd, abort: abort, inputDone: make(chan error, 1)}
	var in io.WriteCloser
	if trial.mode == "file" {
		// Diagnostic upper bound only. A seekable input bypasses the compressed
		// byte progress callback. Reuse the verified open file, never reopen a path.
		progress, ok := input.(*importReader)
		if !ok || abort != nil {
			return nil
		}
		f, ok := progress.source.(*os.File)
		if !ok {
			return nil
		}
		r.trailer.size = progress.total
		if _, err = f.ReadAt(r.trailer.footer[:], progress.total-8); err != nil {
			return nil
		}
		cmd.Stdin = f
	} else {
		if in, err = cmd.StdinPipe(); err != nil {
			return nil
		}
	}
	if r.output, err = cmd.StdoutPipe(); err != nil {
		if in != nil {
			in.Close()
		}
		return nil
	}
	if err = cmd.Start(); err != nil {
		return nil
	}
	// From here on failure is terminal. Never reopen the input or fall back.
	if in == nil {
		r.inputDone <- nil
	} else {
		go func() {
			_, err := io.CopyBuffer(in, io.TeeReader(input, &r.trailer), make([]byte, 256<<10))
			r.inputDone <- err
			in.Close()
		}()
	}
	return r
}

func (r *nativeReader) Read(b []byte) (int, error) {
	if r.finished {
		if r.err != nil {
			return 0, r.err
		}
		return 0, io.EOF
	}
	n, err := r.output.Read(b)
	r.sum = crc32.Update(r.sum, crc32.IEEETable, b[:n])
	r.count += int64(n)
	if err != nil {
		if e := r.finish(err); e != nil {
			return n, e
		}
	}
	return n, err
}

func (r *nativeReader) Close() error {
	if !r.finished {
		r.finish(io.ErrClosedPipe)
	}
	return r.err
}

func (r *nativeReader) finish(reason error) error {
	r.finished = true
	if reason != io.EOF {
		r.cmd.Process.Kill()
	}
	result := r.cmd.Wait()
	trial.process = r.cmd.ProcessState
	// An early native exit can leave the input pump blocked in a network read.
	if r.abort != nil {
		r.abort()
	}
	sourceErr := <-r.inputDone
	switch {
	case reason != io.EOF:
		r.err = reason
	case result != nil:
		r.err = fmt.Errorf("rapidgzip failed: %w", result)
		// A short HTTP response or a progress cancellation can also leave
		// the decoder with a truncated gzip. Preserve both causes.
		if sourceErr != nil && !errors.Is(sourceErr, syscall.EPIPE) {
			r.err = errors.Join(fmt.Errorf("image input: %w", sourceErr), r.err)
		}
	case sourceErr != nil:
		r.err = fmt.Errorf("image input: %w", sourceErr)
	case r.trailer.size < 18 || r.count == 0 ||
		r.sum != binary.LittleEndian.Uint32(r.trailer.footer[:4]) ||
		uint32(r.count) != binary.LittleEndian.Uint32(r.trailer.footer[4:]):
		r.err = errors.New("gzip checksum or size mismatch")
	}
	return r.err
}
