//go:build decklab_deflate && linux && cgo

package visualframe

import (
	"bytes"
	"image"
	"image/png"
	"math/rand"
	"testing"
)

func TestAcceleratedScreenshotMatchesPNGDecoder(t *testing.T) {
	for _, opaque := range []bool{false, true} {
		frame := image.NewNRGBA(image.Rect(0, 0, 257, 149))
		rand.New(rand.NewSource(1)).Read(frame.Pix)
		if opaque {
			for i := 3; i < len(frame.Pix); i += 4 {
				frame.Pix[i] = 255
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, frame); err != nil {
			t.Fatal(err)
		}
		input := buf.Bytes()
		cfg, err := png.DecodeConfig(bytes.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		ref, err := png.Decode(bytes.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		got := platformDecode(input, cfg)
		if got == nil {
			t.Fatal("test screenshot did not use the accelerated path")
		}
		a, b := pixelReader(ref), pixelReader(got)
		for y := 0; y < cfg.Height; y++ {
			for x := 0; x < cfg.Width; x++ {
				if a(x, y) != b(x, y) {
					t.Fatalf("opaque=%v pixel (%d,%d) differs", opaque, x, y)
				}
			}
		}
		bad := bytes.Clone(input)
		bad[64] ^= 0x80
		if platformDecode(bad, cfg) != nil {
			t.Fatal("corrupted IDAT was accepted")
		}
	}
}

func TestInvalidPredictor(t *testing.T) {
	if unfilter([]byte{5, 0, 0, 0}, 1, 1, 3) {
		t.Fatal("unsupported PNG predictor was accepted")
	}
}
