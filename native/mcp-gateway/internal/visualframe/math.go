// The pixel checks below are independently implemented from the observable
// Pillow convert, crop and bicubic resize behavior of the existing assertions.
package visualframe

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"math"
	"runtime"
)

const (
	maxPixels    = 3840 * 2160
	sampleWidth  = 160
	sampleHeight = 90
	// Eight-bit bicubic interpolation rounds at the end of each separable pass.
	precision = 1 << 22
)

func validFrame(img image.Image) bool {
	if img == nil {
		return false
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	return w > 0 && h > 0 && w <= maxPixels/h
}

// PNGColors preserves the integer samples of 16-bit grayscale PNGs with a
// transparency key. The PNG decoder expands these to RGBA, while their RGB8
// conversion must saturate the original grayscale integers, ignoring the key.
func PNGColors(img image.Image, depth, colorType byte) image.Image {
	rgba, ok := img.(*image.NRGBA64)
	if !ok || depth != 16 || colorType != 0 {
		return img
	}
	return grayKeyPNG{rgba}
}

// Reuse the decoder's channels in place. At 4K, copying 16-bit grayscale into
// a second full-size image just to ignore the transparency key costs 16 MiB.
type grayKeyPNG struct{ pixels *image.NRGBA64 }

func (p grayKeyPNG) Bounds() image.Rectangle { return p.pixels.Bounds() }

func (p grayKeyPNG) ColorModel() color.Model { return color.Gray16Model }
func (p grayKeyPNG) Gray16At(x, y int) color.Gray16 {
	return color.Gray16{Y: p.pixels.NRGBA64At(x, y).R}
}
func (p grayKeyPNG) At(x, y int) color.Color { return p.Gray16At(x, y) }

type rgb struct{ r, g, b uint8 }

func (c rgb) gray() uint8 {
	return uint8((19595*int(c.r) + 38470*int(c.g) + 7471*int(c.b) + 32768) >> 16)
}

func straight(c color.Color) rgb {
	p := color.NRGBAModel.Convert(c).(color.NRGBA)
	return rgb{p.R, p.G, p.B}
}

// Select the image layout once. The PNG framebuffer supplies straight colors;
// an RGBA pixel's hidden color still counts even when its alpha is zero.
func pixelReader(img image.Image) func(x, y int) rgb {
	switch p := img.(type) {
	case *image.Gray:
		return func(x, y int) rgb { v := p.GrayAt(x, y).Y; return rgb{v, v, v} }
	case interface{ Gray16At(int, int) color.Gray16 }:
		return func(x, y int) rgb { v := uint8(min(p.Gray16At(x, y).Y, 255)); return rgb{v, v, v} }
	case *image.NRGBA:
		return func(x, y int) rgb { v := p.NRGBAAt(x, y); return rgb{v.R, v.G, v.B} }
	case *image.NRGBA64:
		return func(x, y int) rgb {
			v := p.NRGBA64At(x, y)
			return rgb{uint8(v.R >> 8), uint8(v.G >> 8), uint8(v.B >> 8)}
		}
	case *image.RGBA:
		return func(x, y int) rgb {
			v := p.RGBAAt(x, y)
			if v.A == 255 {
				return rgb{v.R, v.G, v.B}
			}
			return straight(v)
		}
	case *image.RGBA64:
		return func(x, y int) rgb {
			v := p.RGBA64At(x, y)
			if v.A == 65535 {
				return rgb{uint8(v.R >> 8), uint8(v.G >> 8), uint8(v.B >> 8)}
			}
			return straight(v)
		}
	case *image.Paletted:
		palette := make([]rgb, len(p.Palette))
		for i, c := range p.Palette {
			palette[i] = straight(c)
		}
		return func(x, y int) rgb { return palette[p.ColorIndexAt(x, y)] }
	default:
		return func(x, y int) rgb { return straight(img.At(x, y)) }
	}
}

// PNG RGB and RGBA frames are contiguous four-byte pixels in the Go decoder.
type packedRGBA struct {
	pix           []byte
	stride        int
	bounds        image.Rectangle
	premultiplied bool
}

func packedFrame(img image.Image) (packedRGBA, bool) {
	switch im := img.(type) {
	case *image.NRGBA:
		return packedRGBA{im.Pix, im.Stride, im.Rect, false}, true
	case *image.RGBA:
		return packedRGBA{im.Pix, im.Stride, im.Rect, true}, true
	default:
		return packedRGBA{}, false
	}
}

func (p packedRGBA) row(area image.Rectangle, y int) []byte {
	first := (y-p.bounds.Min.Y)*p.stride + (area.Min.X-p.bounds.Min.X)*4
	return p.pix[first : first+4*area.Dx()]
}

func packedColor(v []byte, premultiplied bool) rgb {
	if !premultiplied || v[3] == 255 {
		return rgb{v[0], v[1], v[2]}
	}
	// The PNG decoder emits image.RGBA with opaque alpha. Partial alpha is
	// possible for other image.RGBA callers and requires un-premultiplication.
	a := uint32(v[3])
	if a == 0 {
		return rgb{}
	}
	return rgb{uint8((uint32(v[0]) * 65535 / a) >> 8), uint8((uint32(v[1]) * 65535 / a) >> 8), uint8((uint32(v[2]) * 65535 / a) >> 8)}
}

func grayRow(dst, src []byte, premultiplied bool) {
	for x := range dst {
		i := x * 4
		px := src[i : i+4]
		if premultiplied && px[3] != 255 {
			dst[x] = packedColor(px, true).gray()
		} else {
			dst[x] = (rgb{px[0], px[1], px[2]}).gray()
		}
	}
}

func absDiff(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

// PromptChanged applies the two thresholds to the middle half of each axis.
func PromptChanged(before, after image.Image, fraction float64) (bool, error) {
	if !validFrame(before) || !validFrame(after) {
		return false, errors.New("invalid frame dimensions")
	}
	if math.IsNaN(fraction) || math.IsInf(fraction, 0) || fraction < 0 || fraction > 1 {
		return false, errors.New("invalid change threshold")
	}
	center := func(b image.Rectangle) image.Rectangle {
		return image.Rect(b.Dx()/4, b.Dy()/4, 3*b.Dx()/4, 3*b.Dy()/4).Add(b.Min)
	}
	b, a := center(before.Bounds()), center(after.Bounds())
	if b.Size() != a.Size() {
		return false, nil
	}
	pixels := b.Dx() * b.Dy()
	needLit := pixels / 20
	needChanged := max(1, int(float64(pixels)*fraction))
	oldFrame, oldPacked := packedFrame(before)
	newFrame, newPacked := packedFrame(after)
	readOld, readNew := pixelReader(before), pixelReader(after)
	changed := 0
	for y := 0; y < b.Dy() && changed < needChanged; y++ {
		if oldPacked && newPacked {
			oldRow, newRow := oldFrame.row(b, b.Min.Y+y), newFrame.row(a, a.Min.Y+y)
			if oldFrame.premultiplied == newFrame.premultiplied && bytes.Equal(oldRow, newRow) {
				continue
			}
			for i := 0; i < len(oldRow); i += 4 {
				old, cur := packedColor(oldRow[i:i+4], oldFrame.premultiplied), packedColor(newRow[i:i+4], newFrame.premultiplied)
				if significantChange(old, cur) {
					changed++
				}
			}
		} else {
			for x := 0; x < b.Dx(); x++ {
				if significantChange(readOld(b.Min.X+x, b.Min.Y+y), readNew(a.Min.X+x, a.Min.Y+y)) {
					changed++
				}
			}
		}
	}
	if changed < needChanged {
		return false, nil
	}
	lit := 0
	for y := 0; y < a.Dy() && lit < needLit; y++ {
		if newPacked {
			row := newFrame.row(a, a.Min.Y+y)
			for i := 0; i < len(row); i += 4 {
				if packedColor(row[i:i+4], newFrame.premultiplied).gray() >= 16 {
					lit++
				}
			}
		} else {
			for x := a.Min.X; x < a.Max.X; x++ {
				if readNew(x, a.Min.Y+y).gray() >= 16 {
					lit++
				}
			}
		}
	}
	return lit >= needLit, nil
}

func significantChange(old, cur rgb) bool {
	difference := rgb{absDiff(old.r, cur.r), absDiff(old.g, cur.g), absDiff(old.b, cur.b)}
	return difference.gray() >= 20
}

// Catmull-Rom reconstruction with a two-pixel radius and edge renormalization.
func cubic(x float64) float64 {
	x = math.Abs(x)
	if x < 1 {
		return 1 + x*x*(1.5*x-2.5)
	}
	if x < 2 {
		return (2 - x) * (2 - x) * (1 - x) * 0.5
	}
	return 0
}

type footprint struct {
	first, end          int
	center, step, total float64
	cached              []int32
}

func (p *footprint) coefficient(i int) int32 {
	if p.cached != nil {
		return p.cached[i-p.first]
	}
	return int32(math.Round(cubic((float64(i)+0.5-p.center)*p.step) / p.total * precision))
}

func axisWeights(src, dst int) []footprint {
	ratio := float64(src) / float64(dst)
	radius := 2 * max(1.0, ratio)
	result := make([]footprint, dst)
	// Four source pixels per axis per output at unit scale. Share one tap
	// allocation across all output positions at ordinary desktop sizes.
	maxTaps := min(src, int(math.Ceil(2*radius))+1)
	var pool []int32
	if maxTaps <= 4096 {
		pool = make([]int32, maxTaps*dst)
	}
	for j := range result {
		p := &result[j]
		p.center = (float64(j) + 0.5) * ratio
		p.step = 1 / max(1.0, ratio)
		p.first = max(0, int(p.center-radius+0.5))
		p.end = min(src, int(p.center+radius+0.5))
		for i := p.first; i < p.end; i++ {
			p.total += cubic((float64(i) + 0.5 - p.center) * p.step)
		}
		// A very wide or tall valid frame may have millions of taps. Recompute
		// those on demand instead of allocating another full-size image.
		if pool != nil {
			weights := pool[:p.end-p.first]
			pool = pool[len(weights):]
			for k := range weights {
				weights[k] = p.coefficient(p.first + k)
			}
			p.cached = weights
		}
	}
	return result
}

func quantize(value int64) uint8 {
	return uint8(max(0, min(255, (value+precision/2)>>22)))
}

func scaleRow(scaled, row []uint8, weights []footprint) {
	for x, p := range weights {
		var value int64
		if p.cached != nil {
			pixels := row[p.first:p.end]
			for i, weight := range p.cached {
				value += int64(weight) * int64(pixels[i])
			}
		} else {
			for i := p.first; i < p.end; i++ {
				value += int64(p.coefficient(i)) * int64(row[i])
			}
		}
		scaled[x] = quantize(value)
	}
}

func sampleGray(img image.Image, adaptiveOrder bool) ([]uint8, error) {
	if !validFrame(img) {
		return nil, errors.New("invalid frame dimensions")
	}
	b := img.Bounds()
	w, h, targetW, targetH := b.Dx(), b.Dy(), sampleWidth, sampleHeight
	read := pixelReader(img)
	// Pillow 13 (the Windows bundle) vertically reduces tall images first.
	// Both passes round to eight bits, so axis order matters at thresholds.
	transposed := adaptiveOrder && h > targetH && h-targetH > 2*(w-targetW)
	if transposed {
		w, h, targetW, targetH = h, w, targetH, targetW
		source := read
		read = func(x, y int) rgb { return source(b.Min.X+y, b.Min.Y+x) }
	} else if b.Min != (image.Point{}) {
		source := read
		read = func(x, y int) rgb { return source(b.Min.X+x, b.Min.Y+y) }
	}
	cols := targetW
	if w == 1 {
		// Every horizontal output pixel is identical.
		cols = 1
	}
	horizontal, vertical := axisWeights(w, cols), axisWeights(h, targetH)
	row, scaled := make([]uint8, w), make([]uint8, cols)
	// Each vertical kernel only spans neighboring rows. Flush at its last
	// source row so a large screen need only keep the overlapping rows live.
	slots, earliest := 0, 0
	for j, p := range vertical {
		for vertical[earliest].end <= p.first {
			earliest++
		}
		slots = max(slots, j-earliest+1)
	}
	sum := make([]int64, cols*slots)
	result := make([]uint8, sampleWidth*sampleHeight)
	raw, packed := packedFrame(img)
	var previous []byte
	firstRow := 0
	for y := 0; y < h; y++ {
		if packed && !transposed {
			line := raw.row(b, b.Min.Y+y)
			if !bytes.Equal(previous, line) {
				grayRow(row, line, raw.premultiplied)
				scaleRow(scaled, row, horizontal)
			}
			previous = line
		} else {
			for x := range row {
				row[x] = read(x, y).gray()
			}
			scaleRow(scaled, row, horizontal)
		}
		for firstRow < targetH && y >= vertical[firstRow].end {
			firstRow++
		}
		for j := firstRow; j < targetH && vertical[j].first <= y; j++ {
			weight := int64(vertical[j].coefficient(y))
			slot := j % slots
			target := sum[slot*cols : (slot+1)*cols]
			for x, v := range scaled {
				target[x] += weight * int64(v)
			}
			if y+1 == vertical[j].end {
				for x := 0; x < targetW; x++ {
					dst := j*sampleWidth + x
					if transposed {
						dst = x*sampleWidth + j
					}
					result[dst] = quantize(target[min(cols-1, x)])
				}
				clear(target)
			}
		}
	}
	return result, nil
}

// Nonblack returns the fraction of pixels strictly brighter than 24 in an
// 8-bit grayscale frame down- or up-sampled to the existing 160×90 grid.
func Nonblack(img image.Image) (float64, error) {
	gray, err := sampleGray(img, runtime.GOOS == "windows")
	if err != nil {
		return 0, err
	}
	lit := 0
	for _, v := range gray {
		if v > 24 {
			lit++
		}
	}
	return float64(lit) / float64(len(gray)), nil
}
