package flashplan

import (
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"os"
)

// One import per process. Only a newly created large file can receive credit.
// Its bytes must have been read back from the file, including sparse holes.
type readback struct {
	info os.FileInfo
	sum  hash.Hash
}

var verified = map[string]readback{}

type notifyingReader struct {
	io.Reader
	file      *os.File
	committed chan int64
	since     int
}

func (r *notifyingReader) Read(p []byte) (int, error) {
	// We are on the writer goroutine between writes. Seek alone does not
	// extend a sparse file. Only advertise the visible extent after writes.
	if r.since >= 4<<20 {
		r.since = 0
		if fi, err := r.file.Stat(); err == nil {
			select {
			case r.committed <- fi.Size():
			default:
			}
		}
	}
	n, err := r.Reader.Read(p)
	r.since += n
	return n, err
}

func copyCheckedMember(dst *os.File, src io.Reader, size int64) (int64, error, error) {
	if size < 32<<20 || ImportDecoder != "rapidgzip" {
		n, e := copySparseFile(dst, src)
		return n, e, dst.Close()
	}
	f, err := os.Open(dst.Name())
	if err != nil {
		dst.Close()
		return 0, err, nil
	}
	defer f.Close()
	sum := sha256.New()
	source := &notifyingReader{Reader: src, file: dst, committed: make(chan int64, 1)}
	joined := make(chan struct{})
	var count int64
	var readErr error
	go func() {
		defer close(joined)
		buf := make([]byte, 1<<20)
		for offset := range source.committed {
			if readErr != nil || offset <= count || offset > size {
				continue
			}
			var n int64
			n, readErr = io.CopyBuffer(sum, io.LimitReader(f, offset-count), buf)
			count += n
		}
	}()
	n, copyErr := copySparseFile(dst, source)
	closeErr := dst.Close()
	if copyErr == nil && closeErr == nil && n == size {
		source.committed <- n
	}
	close(source.committed)
	<-joined
	switch {
	case copyErr != nil || closeErr != nil || n != size:
		return n, copyErr, closeErr
	case readErr != nil:
		return n, readErr, nil
	case count != size:
		return n, io.ErrUnexpectedEOF, nil
	}
	fi, err := f.Stat()
	if err != nil {
		return n, err, nil
	}
	if fi.Size() != size || !fi.Mode().IsRegular() {
		return n, errors.New("image member changed during preparation"), nil
	}
	verified[dst.Name()] = readback{fi, sum}
	return n, nil, nil
}

func priorReadback(f *os.File, info os.FileInfo, sum hash.Hash, done *int64, total int64, emit Emit) (hash.Hash, error) {
	rec, ok := verified[f.Name()]
	if !ok {
		return sum, nil
	}
	delete(verified, f.Name())
	actual, err := f.Stat()
	if err != nil || !os.SameFile(rec.info, info) || !os.SameFile(actual, info) ||
		!rec.info.ModTime().Equal(info.ModTime()) || rec.info.Size() != info.Size() ||
		!actual.ModTime().Equal(info.ModTime()) || actual.Size() != info.Size() {
		return nil, errors.New("image member changed during preparation")
	}
	if _, err = f.Seek(info.Size(), io.SeekStart); err != nil {
		return nil, err
	}
	*done += info.Size()
	if emit != nil {
		err = emit(Event{Event: "progress", Phase: "checking-payloads", Done: *done, Total: total})
	}
	return rec.sum, err
}
