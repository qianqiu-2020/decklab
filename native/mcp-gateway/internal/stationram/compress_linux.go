package stationram

import (
	"encoding/binary"
	"errors"
	"fmt"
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
		err = b.run(f, limit, name, args...)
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
	if err := pack("pigz", "-p", strconv.Itoa(pigzThreads), "-1nc", root); !errors.Is(err, errToolFailed) {
		return "pigz", err
	}
	return "gzip", pack("gzip", "-1nc", root)
}
