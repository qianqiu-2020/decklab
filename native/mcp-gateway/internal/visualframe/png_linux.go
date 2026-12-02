//go:build decklab_deflate && linux && cgo

package visualframe

/*
#include <libdeflate.h>

static int inflate_rows(const void *src, size_t src_len, void *dst, size_t dst_len) {
    struct libdeflate_decompressor *decoder = libdeflate_alloc_decompressor();
    if (!decoder) return 0;
    enum libdeflate_result result = libdeflate_zlib_decompress(decoder, src, src_len, dst, dst_len, NULL);
    libdeflate_free_decompressor(decoder);
    return result == LIBDEFLATE_SUCCESS;
}
*/
import "C"

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"unsafe"
)

// Desktop frames contain untagged RGB8 or RGBA8 scanlines. All other PNG
// formats continue through image/png, including palettes and Adam7.
func screenshotData(data []byte) ([]byte, int) {
	if data[24] != 8 || (data[25] != 2 && data[25] != 6) || data[28] != 0 {
		return nil, 0
	}
	var idat [][]byte
	for offset := 33; offset <= len(data)-12; {
		size := int(binary.BigEndian.Uint32(data[offset:]))
		if size > len(data)-offset-12 {
			return nil, 0
		}
		end := offset + 8 + size
		kind := string(data[offset+4 : offset+8])
		if (kind != "IDAT" && kind != "IEND") ||
			crc32.ChecksumIEEE(data[offset+4:end]) != binary.BigEndian.Uint32(data[end:]) {
			return nil, 0
		}
		if kind == "IEND" {
			if size != 0 || end+4 != len(data) || len(idat) == 0 {
				return nil, 0
			}
			channels := 3
			if data[25] == 6 {
				channels = 4
			}
			if len(idat) == 1 {
				return idat[0], channels
			}
			return bytes.Join(idat, nil), channels
		}
		if size > 0 {
			if len(idat) >= 4096 {
				return nil, 0
			}
			idat = append(idat, data[offset+8:end])
		}
		offset = end + 4
	}
	return nil, 0
}

func paeth(left, above, corner byte) byte {
	p := int(left) + int(above) - int(corner)
	a, b, c := p-int(left), p-int(above), p-int(corner)
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	if c < 0 {
		c = -c
	}
	if a <= b && a <= c {
		return left
	}
	if b <= c {
		return above
	}
	return corner
}

// Invert the five PNG predictors in place. The leading filter byte stays
// between rows, and image.NRGBA can carry this exact byte stride.
func unfilter(scan []byte, width, height, channels int) bool {
	stride := width*channels + 1
	zero := make([]byte, stride-1)
	prev := zero
	for y := 0; y < height; y++ {
		line := scan[y*stride : (y+1)*stride]
		filter := line[0]
		row := line[1:]
		switch filter {
		case 0:
		case 1:
			for i := channels; i < len(row); i++ {
				row[i] += row[i-channels]
			}
		case 2:
			for i, v := range prev {
				row[i] += v
			}
		case 3:
			for i := 0; i < channels; i++ {
				row[i] += prev[i] / 2
			}
			for i := channels; i < len(row); i++ {
				row[i] += byte((int(row[i-channels]) + int(prev[i])) / 2)
			}
		case 4:
			for i := 0; i < channels; i++ {
				row[i] += prev[i]
			}
			for i := channels; i < len(row); i++ {
				row[i] += paeth(row[i-channels], prev[i], prev[i-channels])
			}
		default:
			return false
		}
		prev = row
	}
	return true
}

func platformDecode(data []byte, config image.Config) image.Image {
	// Text-oriented desktops decompress quickly with the standard library.
	// Dense video/photo frames benefit from the system's optimized inflater.
	if len(data) < config.Width*config.Height/2 {
		return nil
	}
	compressed, channels := screenshotData(data)
	if len(compressed) == 0 {
		return nil
	}
	stride := 1 + channels*config.Width
	scan := make([]byte, stride*config.Height)
	if C.inflate_rows(unsafe.Pointer(&compressed[0]), C.size_t(len(compressed)), unsafe.Pointer(&scan[0]), C.size_t(len(scan))) == 0 ||
		!unfilter(scan, config.Width, config.Height, channels) {
		return nil
	}
	bounds := image.Rect(0, 0, config.Width, config.Height)
	if channels == 4 {
		return &image.NRGBA{Pix: scan[1:], Stride: stride, Rect: bounds}
	}
	out := image.NewRGBA(bounds)
	for y := 0; y < config.Height; y++ {
		row := scan[y*stride+1 : (y+1)*stride]
		dst := out.Pix[y*out.Stride : (y+1)*out.Stride]
		for x := 0; x < config.Width; x++ {
			dst[4*x], dst[4*x+1], dst[4*x+2], dst[4*x+3] = row[3*x], row[3*x+1], row[3*x+2], 255
		}
	}
	return out
}
