//go:build linux || darwin

package stationram

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz"
)

func streamDecoder(name string, r io.Reader) (io.ReadCloser, error) {
	switch name {
	case "gzip":
		return gzip.NewReader(r)
	case "zstd":
		d, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(128<<20))
		if err != nil {
			return nil, err
		}
		return d.IOReadCloser(), nil
	case "xz":
		d, err := (xz.ReaderConfig{DictCap: 64 << 20}).NewReader(r)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(d), nil
	case "lz4":
		return io.NopCloser(lz4.NewReader(r)), nil
	case "bzip2":
		return io.NopCloser(bzip2.NewReader(r)), nil
	default:
		return nil, errors.New("unsupported boot data compression")
	}
}

func unpackModule(ctx context.Context, data []byte, codec string) ([]byte, error) {
	r, err := streamDecoder(codec, checkedReader{ctx, bytes.NewReader(data)})
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out, err := io.ReadAll(io.LimitReader(checkedReader{ctx, r}, maxAsset+1))
	if err != nil || len(out) == 0 || len(out) > maxAsset {
		return nil, errors.New("invalid compressed overlay module")
	}
	return out, nil
}

var badCPIO = errors.New("invalid or oversized initramfs archive")

type initrdIndex struct {
	paths []string
	bytes int
}

// A newc entry has thirteen fixed-width hexadecimal fields. Stream the
// content to a discard/checksum sink, never to a path supplied by the image.
func (idx *initrdIndex) archive(r *bufio.Reader) error {
	var header [110]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return badCPIO
		}
		magic := string(header[:6])
		if magic != "070701" && magic != "070702" {
			return badCPIO
		}
		var fields [13]int64
		for i := range fields {
			n, err := strconv.ParseUint(string(header[6+8*i:14+8*i]), 16, 32)
			if err != nil {
				return badCPIO
			}
			fields[i] = int64(n)
		}
		size, length := fields[6], fields[11]
		if length < 2 || length > 4096 || size > gib {
			return badCPIO
		}
		buf := make([]byte, length+(-(110+length)&3))
		if _, err := io.ReadFull(r, buf); err != nil || buf[length-1] != 0 || bytes.ContainsAny(buf[:length-1], "\x00\r\n") {
			return badCPIO
		}
		name := string(buf[:length-1])
		if name == "TRAILER!!!" {
			if size != 0 {
				return badCPIO
			}
			return nil
		}
		idx.bytes += len(name) + 1
		if name[0] == '/' || strings.Contains("/"+name+"/", "/../") || len(idx.paths) >= 262144 || idx.bytes > 32<<20 {
			return badCPIO
		}
		idx.paths = append(idx.paths, path.Clean(name))
		if magic == "070702" {
			var sum cpioSum
			if _, err := io.CopyN(&sum, r, size); err != nil || uint32(sum) != uint32(fields[12]) {
				return badCPIO
			}
		} else if _, err := io.CopyN(io.Discard, r, size); err != nil {
			return badCPIO
		}
		if _, err := r.Discard(int(-size & 3)); err != nil {
			return badCPIO
		}
	}
}

type cpioSum uint32

func (s *cpioSum) Write(data []byte) (int, error) {
	for _, b := range data {
		*s += cpioSum(b)
	}
	return len(data), nil
}

func initrdHeader(r *bufio.Reader) ([]byte, error) {
	for {
		h, err := r.Peek(1)
		if err != nil {
			return nil, err
		}
		if h[0] != 0 {
			return r.Peek(6)
		}
		block, _ := r.Peek(r.Buffered())
		n := len(block) - len(bytes.TrimLeft(block, "\x00"))
		if _, err := r.Discard(n); err != nil {
			return nil, err
		}
	}
}

// A gzip member can be followed by zero alignment bytes in an initramfs.
// Read every member through its checksum and accept only zero padding or a
// complete next member. Trimming zeros would also strip a valid gzip footer.
type initrdGzip struct {
	*gzip.Reader
	src *bufio.Reader
}

func (g *initrdGzip) Read(p []byte) (int, error) {
	for {
		n, err := g.Reader.Read(p)
		if err != io.EOF {
			return n, err
		}
		h, tail := initrdHeader(g.src)
		if tail == io.EOF && len(h) == 0 {
			return n, io.EOF
		}
		if tail != nil || g.Reader.Reset(g.src) != nil {
			return n, badCPIO
		}
		g.Multistream(false)
		if n != 0 {
			return n, nil
		}
	}
}

// Linux may prepend one or more uncompressed early CPIO archives before
// the main compressed archive. Bound both the expansion and the name list.
func initrdFiles(ctx context.Context, data []byte) ([]string, error) {
	r := bufio.NewReader(checkedReader{ctx, bytes.NewReader(data)})
	var idx initrdIndex
	var decoded *io.LimitedReader
	for {
		h, err := initrdHeader(r)
		if errors.Is(err, io.EOF) && len(h) == 0 && len(idx.paths) != 0 && (decoded == nil || decoded.N > 0) {
			return idx.paths, nil
		}
		if err != nil {
			return nil, badCPIO
		}
		if string(h) == "070701" || string(h) == "070702" {
			if err = idx.archive(r); err != nil {
				return nil, err
			}
			continue
		}
		if decoded != nil {
			return nil, badCPIO
		}
		var codec string
		switch {
		case bytes.HasPrefix(h, []byte{0x1f, 0x8b}):
			codec = "gzip"
		case bytes.HasPrefix(h, []byte("\x28\xb5\x2f\xfd")):
			codec = "zstd"
		case bytes.Equal(h, []byte("\xfd7zXZ\x00")):
			codec = "xz"
		case bytes.HasPrefix(h, []byte("\x04\x22\x4d\x18")), bytes.HasPrefix(h, []byte("\x02\x21\x4c\x18")):
			codec = "lz4"
		case bytes.HasPrefix(h, []byte("BZh")):
			codec = "bzip2"
		default:
			return nil, badCPIO
		}
		stream, err := streamDecoder(codec, r)
		if err != nil {
			return nil, err
		}
		if gz, ok := stream.(*gzip.Reader); ok {
			gz.Multistream(false)
			stream = &initrdGzip{gz, r}
		}
		defer stream.Close()
		decoded = &io.LimitedReader{R: checkedReader{ctx, stream}, N: gib + 1}
		r = bufio.NewReader(decoded)
	}
}
