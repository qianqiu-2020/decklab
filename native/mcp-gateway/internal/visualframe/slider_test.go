package visualframe

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"testing"
)

// The inactive trough and the handle are independent of the highlight.
// Moving just the right edge by one pixel must suppress the refinement.
func sliderExample(x int, fault string) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 320, 96))
	fill := func(r image.Rectangle, c color.Color) {
		draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
	}
	fill(img.Bounds(), color.Gray{245})
	y, left, right := 46, 32, 286
	switch fault {
	case "shifted":
		left++
	case "other-row":
		y++
	case "longer":
		right++
	case "shorter":
		right--
	}
	if fault != "no-trough" {
		fill(image.Rect(left, y-2, right, y+2), color.Gray{210})
	}
	blue := color.RGBA{48, 133, 220, 255}
	fill(image.Rect(left, y-2, x-10, y+2), blue)
	if fault == "second" {
		fill(image.Rect(left, y+6, x-10, y+9), blue)
	}
	if fault == "break" {
		fill(image.Rect(196, y-2, 198, y+2), color.Gray{245})
	}
	if fault != "no-handle" {
		for i := -11; i <= 10; i++ {
			for j := -11; j <= 10; j++ {
				r := (2*i+1)*(2*i+1) + (2*j+1)*(2*j+1)
				if r <= 400 || fault == "square" && i >= -10 && i <= 9 && j >= -10 && j <= 9 {
					img.Set(x+i, y+j, color.Gray{255})
				} else if r <= 484 && (i >= 0 || j < -2 || j >= 2) {
					img.Set(x+i, y+j, color.Gray{161})
				}
			}
		}
	}
	switch fault {
	case "rounded":
		// The outer pixel may be background while its mirror on the
		// opposite side is inside the darker antialiased outline.
		img.Set(x+8, y-8, color.Gray{254})
		img.Set(x+7, y-8, color.Gray{230})
		// The cap blends into the background over the last two columns.
		if x+10 < right-2 {
			fill(image.Rect(right-2, y-1, right-1, y+1), color.Gray{211})
			fill(image.Rect(right-1, y-1, right, y+1), color.Gray{218})
		}
	case "ambiguous-cap":
		fill(image.Rect(x+11, y-9, right+4, y-6), color.Gray{230})
		fill(image.Rect(right, y-1, right+4, y+1), color.Gray{230})
		img.Set(right-2, y-1, color.Gray{217})
		img.Set(right-1, y-1, color.Gray{220})
	case "broken-cap":
		img.Set(right-1, y, color.Gray{218})
	case "missing-rim":
		img.Set(x+7, y-8, color.Gray{255})
		img.Set(x+8, y-8, color.Gray{255})
	case "occluded":
		img.Set(x+8, y-8, color.Transparent)
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func TestSliderFullReturn(t *testing.T) {
	first, low := sliderExample(284, ""), sliderExample(100, "")
	for _, tc := range []string{"full", "rounded", "rounded-short", "ambiguous-cap", "broken-cap", "missing-rim", "short-one", "short-six", "longer", "shorter", "shifted", "other-row", "no-handle", "no-trough", "occluded", "square", "second", "break", "wrong-origin", "wrong-target", "wrong-direction", "out-of-range", "width", "invalid", "uncertain"} {
		t.Run(tc, func(t *testing.T) {
			a, b, w := first, low, 320
			down := [2]image.Point{{282, 46}, {102, 46}}
			up := [2]image.Point{{102, 46}, {282, 46}}
			switch tc {
			case "full":
			case "rounded":
				a, b = sliderExample(284, "rounded"), sliderExample(100, "rounded")
			case "rounded-short":
				a, b = sliderExample(283, "rounded"), sliderExample(100, "rounded")
			case "short-one":
				a = sliderExample(283, "")
			case "short-six":
				a = sliderExample(278, "")
			case "wrong-origin":
				down[0].X -= 15
			case "wrong-target":
				up[1].Y -= 11
			case "wrong-direction":
				up = down
			case "out-of-range":
				up[0].X = 411
			case "width":
				w++
			case "invalid":
				b = b[:32]
			case "uncertain":
				a = sliderExample(284, "no-handle")
			default:
				b = sliderExample(100, tc)
			}
			got, changed := SliderReturn(a, b, w, 96, down, up)
			want := up
			refined := tc == "full" || tc == "rounded"
			if refined {
				want = [2]image.Point{{100, 46}, {292, 46}}
			}
			if changed != refined || got != want {
				t.Fatal("wrong gesture", changed, got, want)
			}
		})
	}
}
