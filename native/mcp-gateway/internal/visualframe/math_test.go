package visualframe

import (
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"math"
	"testing"
)

// Colored, frequently transparent samples around the assertion's threshold.
// Goldens are the actual grayscale output of Pillow 9.0.1 and 13.0.0.
func patternedFrame(w, h int) *image.NRGBA {
	bounds := image.Rect(-3, 7, w-3, h+7)
	img := image.NewNRGBA(bounds)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			channel := func(c int) uint8 {
				return uint8((17*x + 31*y + 3*x*y + c*11 + (x ^ (y + c*19))) % 51)
			}
			alphas := [3]uint8{0, 128, 255}
			img.SetNRGBA(x+bounds.Min.X, y+bounds.Min.Y, color.NRGBA{
				R: channel(0), G: channel(1), B: channel(2), A: alphas[(x+y)%3],
			})
		}
	}
	return img
}

func TestBicubicAgainstPillow(t *testing.T) {
	for _, tc := range []struct {
		w, h          int
		adaptiveOrder bool
		digest        string
	}{
		{1, 217, false, "6d939a1729820732008ae91699f62e29f6fc447bb737b3b74f3e74420def0652"},
		{63, 37, false, "a2008afa6701d29311df5dbf4573e62a6b72704faa83de498ae76fae24a1dd1d"},
		{160, 90, false, "4988203ccef10d8d07fc599403d5826204589cf75a20fc7ac028b4ea38fbb16d"},
		{317, 90, false, "62320544e038951c98717adf5cdbe6016a4cce7649b9c3775f4e789204376b85"},
		{160, 211, true, "89ca4135d8fee53136b77ac736e98c7e059b4888db86d72e523d9db90d5ee118"},
		{317, 213, true, "bde66a013aae1ab09cb3ee1ebe8f603a99d390fafe537a48ffd4065abb1535f5"},
		{81, 241, false, "db2f728325e23b8e5de1cc34ab76dbfec00170689f7b29b1e19c541759823827"},
		{81, 241, true, "2dbd6c27951d96f3bb60b4fd715a5e7949cc88cea6122ce70f5e3bcd3c635b1b"},
	} {
		t.Run(fmt.Sprintf("%dx%d/adaptive=%t", tc.w, tc.h, tc.adaptiveOrder), func(t *testing.T) {
			pixels, err := sampleGray(patternedFrame(tc.w, tc.h), tc.adaptiveOrder)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256(pixels)); got != tc.digest {
				t.Fatalf("grayscale SHA-256 %s, want %s", got, tc.digest)
			}
		})
	}
}

func TestStraightPNGColorsAndThreshold(t *testing.T) {
	one := image.Rect(0, 0, 1, 1)
	palette := image.NewPaletted(one, color.Palette{color.NRGBA{R: 255, A: 0}})
	transparent := image.NewNRGBA(one)
	transparent.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 0})
	gray16 := image.NewGray16(one)
	gray16.SetGray16(0, 0, color.Gray16{Y: 256})
	grayKey := image.NewNRGBA64(one)
	grayKey.SetNRGBA64(0, 0, color.NRGBA64{R: 256, G: 256, B: 256, A: 0})
	for _, tc := range []struct {
		name  string
		frame image.Image
		value uint8
	}{
		{"transparent palette red", palette, 76},
		{"transparent red", transparent, 76},
		{"saturated gray integer", gray16, 255},
		{"transparent gray integer", PNGColors(grayKey, 16, 0), 255},
		{"sixteen-bit grayscale with alpha channel", PNGColors(grayKey, 16, 4), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pixelReader(tc.frame)(0, 0).gray(); got != tc.value {
				t.Fatalf("grayscale %d, want %d", got, tc.value)
			}
		})
	}
	img := image.NewGray(one)
	for _, tc := range []struct {
		gray  uint8
		ratio float64
	}{{24, 0}, {25, 1}} {
		img.SetGray(0, 0, color.Gray{Y: tc.gray})
		if got, err := Nonblack(img); err != nil || got != tc.ratio {
			t.Fatalf("gray %d: got %v, %v", tc.gray, got, err)
		}
	}
}

func TestPromptThresholdAndCrop(t *testing.T) {
	before, after := image.NewGray(image.Rect(0, 0, 20, 20)), image.NewGray(image.Rect(0, 0, 21, 21))
	for x := 5; x < 10; x++ {
		after.SetGray(x, 5, color.Gray{Y: 20})
	}
	after.SetGray(0, 0, color.Gray{Y: 255})
	check := func(fraction float64, want bool) {
		t.Helper()
		if got, err := PromptChanged(before, after, fraction); got != want || err != nil {
			t.Fatalf("prompt change at %g: got %t, %v; want %t", fraction, got, err, want)
		}
	}
	check(.05, true)
	check(.06, false)
	after.SetGray(5, 5, color.Gray{Y: 19})
	check(.05, false)
	check(.04, true)
	after.SetGray(5, 5, color.Gray{Y: 15})
	check(.04, false)
	if got, err := PromptChanged(before, image.NewGray(image.Rect(0, 0, 22, 22)), 0); err != nil || got {
		t.Fatalf("different crop dimensions: got %t, %v", got, err)
	}
}

func TestInvalidFrames(t *testing.T) {
	valid := image.NewGray(image.Rect(0, 0, 1, 1))
	for _, frame := range []image.Image{nil, image.NewGray(image.Rectangle{}), image.NewUniform(color.Black)} {
		if _, err := Nonblack(frame); err == nil {
			t.Error("accepted invalid frame size")
		}
		if _, err := PromptChanged(valid, frame, .1); err == nil {
			t.Error("accepted invalid prompt frame size")
		}
	}
	for _, fraction := range []float64{-1, 2, math.NaN(), math.Inf(1)} {
		if _, err := PromptChanged(valid, valid, fraction); err == nil {
			t.Errorf("accepted fraction %v", fraction)
		}
	}
}

// Benchmark the assertion itself separately from PNG decoding and process startup.
func BenchmarkPixelChecks(b *testing.B) {
	for _, dense := range []bool{false, true} {
		const w, h = 1280, 800
		img := patternedFrame(w, h)
		if !dense {
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					c := color.NRGBA{R: 23, G: 31, B: 40, A: 255}
					if x >= 40 && x < 1100 && y%55 < 42 {
						c = color.NRGBA{R: 210, G: 211, B: 211, A: 255}
					}
					img.SetNRGBA(img.Rect.Min.X+x, img.Rect.Min.Y+y, c)
				}
			}
		}
		name := "ui"
		if dense {
			name = "dense"
		}
		b.Run(name+"/nonblack", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Nonblack(img); err != nil {
					b.Fatal(err)
				}
			}
		})
		same := image.NewNRGBA(img.Rect)
		copy(same.Pix, img.Pix)
		b.Run(name+"/unchanged", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := PromptChanged(img, same, .1); err != nil {
					b.Fatal(err)
				}
			}
		})
		next := image.NewNRGBA(img.Rect)
		copy(next.Pix, img.Pix)
		for y := h / 4; y < h/2; y++ {
			for x := w / 4; x < w/2; x++ {
				next.SetNRGBA(img.Rect.Min.X+x, img.Rect.Min.Y+y, color.NRGBA{R: 255, G: 127, B: 13, A: 255})
			}
		}
		b.Run(name+"/changed", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if ok, err := PromptChanged(img, next, .1); !ok || err != nil {
					b.Fatal(ok, err)
				}
			}
		})
	}
}

func TestMixedAlphaRepresentations(t *testing.T) {
	// Identical bytes have different RGB values in premultiplied and straight
	// images. Include row padding via a subimage, as in a cropped desktop.
	r := image.Rect(0, 0, 8, 6)
	before := image.NewRGBA(image.Rect(0, 0, 13, 7)).SubImage(r).(*image.RGBA)
	after := image.NewNRGBA(image.Rect(0, 0, 11, 7)).SubImage(r).(*image.NRGBA)
	for y := 0; y < r.Dy(); y++ {
		for x := 0; x < r.Dx(); x++ {
			before.SetRGBA(x, y, color.RGBA{R: 16, G: 16, B: 16, A: 32})
			after.SetNRGBA(x, y, color.NRGBA{R: 16, G: 16, B: 16, A: 32})
		}
	}
	if changed, err := PromptChanged(before, after, 1); !changed || err != nil {
		t.Fatalf("expected change at identical RGBA bytes: %v, %v", changed, err)
	}
	for _, tc := range []struct {
		img  image.Image
		want float64
	}{{before, 1}, {after, 0}} {
		if got, err := Nonblack(tc.img); got != tc.want || err != nil {
			t.Fatalf("got %v, %v; want %v", got, err, tc.want)
		}
	}
}
