//go:build linux || darwin

package stationram

import (
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

const pigzThreads = 4

// Both compressors write a single gzip member. Check the header and the
// trailer against the extracted root. ISIZE wraps every 4 GiB.
func checkRootGzip(f *os.File, size int64, crc uint32) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	bad := fmt.Errorf("%w: invalid compressed root filesystem", errToolFailed)
	if st.Size() < 20 {
		return bad
	}
	var header [3]byte
	var trailer [8]byte
	if _, err = f.ReadAt(header[:], 0); err != nil {
		return err
	}
	if _, err = f.ReadAt(trailer[:], st.Size()-8); err != nil {
		return err
	}
	if header != [3]byte{0x1f, 0x8b, 8} || binary.LittleEndian.Uint32(trailer[:4]) != crc ||
		binary.LittleEndian.Uint32(trailer[4:]) != uint32(size) {
		return bad
	}
	return nil
}

// Only a compressor failure permits one local fallback. Each attempt owns
// its output and shares the same preparation deadline and byte limit.
func (b *builder) compressRoot(root string, size int64, crc uint32, limit int64) (string, error) {
	path := b.p("rootfs.gz")
	pack := func(name string, args ...string) error {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		if b.native != nil {
			err = b.packRoot(f, limit, root)
		} else {
			err = b.run(f, limit, name, args...)
		}
		if err == nil {
			err = checkRootGzip(f, size, crc)
		}
		if end := f.Close(); end != nil {
			err = end
		}
		if err != nil {
			if cleanup := os.Remove(path); cleanup != nil {
				return cleanup
			}
		}
		return err
	}
	if b.native == nil {
		if err := pack("pigz", "-p", strconv.Itoa(pigzThreads), "-1nc", root); !errors.Is(err, errToolFailed) {
			return "pigz", err
		}
	}
	return "gzip", pack("gzip", "-1nc", root)
}

func (b *builder) packRoot(dst io.Writer, limit int64, root string) error {
	f, err := os.Open(root)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := gzip.NewWriterLevel(&bounded{dst: dst, left: limit}, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if _, err = io.Copy(w, checkedReader{b.ctx, f}); err != nil {
		return err
	}
	return w.Close()
}
