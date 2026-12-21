package visualframe

import "image"

// SliderFill finds a single thin, coloured horizontal track close to the
// handle in the original PNG. Allow space for the knob and pointer offset
// when locating a track, never when comparing its two end positions.
func SliderFill(data []byte, width, height, x, y int) image.Rectangle {
	img, err := decodePNG(data)
	if err != nil || img.Bounds() != image.Rect(0, 0, width, height) {
		return image.Rectangle{}
	}
	return sliderFill(img, x, y)
}

func sliderFill(img image.Image, x, y int) image.Rectangle {
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	if !image.Pt(x, y).In(img.Bounds()) {
		return image.Rectangle{}
	}
	var track image.Rectangle
	for row := max(0, y-12); row <= min(height-1, y+12); row++ {
		start := -1
		for col := 0; col <= width; col++ {
			if col < width {
				r, g, b, a := img.At(col, row).RGBA()
				if a == 0xffff && max(r, g, b)-min(r, g, b) >= 0x3000 {
					if start < 0 {
						start = col
					}
					continue
				}
			}
			if start >= 0 && col-start >= 24 && col >= x-24 && col <= x+24 {
				line := image.Rect(start, row, col, row+1)
				if !track.Empty() && (row != track.Max.Y || !line.Overlaps(track.Add(image.Pt(0, 1)))) {
					return image.Rectangle{}
				}
				track = track.Union(line)
			}
			start = -1
		}
	}
	if track.Dy() < 2 || track.Dy() > 16 || track.Min.Y <= y-12 || track.Max.Y > y+12 {
		return image.Rectangle{}
	}
	return track
}

// Only adjust a return drag when the lowered image exposes the entire end
// of the same trough under the original handle. A coloured bar alone cannot
// tell a full slider from one a few pixels short.
func SliderReturn(initial, lowered []byte, width, height int, down, up [2]image.Point) ([2]image.Point, bool) {
	a, err := decodePNG(initial)
	if err != nil || a.Bounds() != image.Rect(0, 0, width, height) {
		return up, false
	}
	b, err := decodePNG(lowered)
	if err != nil || a.Bounds() != b.Bounds() {
		return up, false
	}
	first := sliderFill(a, down[0].X, down[0].Y)
	low := sliderFill(b, up[0].X, up[0].Y)
	if first.Empty() || low.Empty() || first.Min != low.Min || first.Max.Y != low.Max.Y || first.Max.X <= low.Max.X ||
		down[0].X <= down[1].X || up[0].X >= up[1].X {
		return up, false
	}
	hi, r := handle(a, first)
	lo, r2 := handle(b, low)
	if r == 0 || r2 != r || !fullTrack(b, low, lo.X+r+6, hi) {
		return up, false
	}
	// All four targets must already be inside the respective handles.
	// Stay inside the original handle even at the furthest drop point.
	inside := func(p, q image.Point) bool {
		d := p.Sub(q)
		return d.X*d.X+d.Y*d.Y < r*r
	}
	if !inside(down[0], hi) || !inside(down[1], lo) || !inside(up[0], lo) || !inside(up[1], hi) {
		return up, false
	}
	end := hi.Add(image.Pt(r-2, 0))
	if up[1].X > end.X {
		return up, false
	}
	adjusted := [2]image.Point{lo, end}
	return adjusted, adjusted != up
}

// A light round handle has a flat centre, a darker rim and narrower
// horizontal sections above and below the coloured track. Unknown themes,
// clipped handles and ambiguous dimensions keep the original gesture.
func handle(img image.Image, fill image.Rectangle) (image.Point, int) {
	left, y := fill.Max.X, (fill.Min.Y+fill.Max.Y)/2
	none := image.Point{}
	if left+25 >= img.Bounds().Dx() || y < 14 || y+14 >= img.Bounds().Dy() {
		return none, 0
	}
	face := neutral(img, left+4, y)
	if face < 160 {
		return none, 0
	}
	width := 0
	for width < 25 && neutral(img, left+width, y) >= face-14 {
		width++
	}
	if width < 14 || width > 24 || width%2 != 0 {
		return none, 0
	}
	r := width / 2
	x := left + r
	for _, sign := range []int{-1, 1} {
		edge := y + r
		if sign < 0 {
			edge = y - r - 1
		}
		row := y + sign*(r-2)
		rim := neutral(img, x, edge)
		// Even-width handles are centred between x-1 and x. Sample
		// mirrored pairs so a bright pixel just outside the rim cannot
		// hide it. Both pixels must still be opaque and neutral.
		lhs := min(neutral(img, x-r+1, row), neutral(img, x-r+2, row))
		rhs := min(neutral(img, x+r-2, row), neutral(img, x+r-3, row))
		if min(rim, lhs, rhs) < 0 || rim > face-14 || neutral(img, x, row) < face-4 || max(lhs, rhs) >= face-2 {
			return none, 0
		}
	}
	return image.Pt(x, y), r
}

func neutral(img image.Image, x, y int) int {
	r, g, b, a := img.At(x, y).RGBA()
	if a != 0xffff || max(r, g, b)-min(r, g, b) > 16*257 {
		return -1
	}
	return int(g >> 8)
}

// On the rounded trough the handle centre stops one cap radius before
// the right edge. Check both centre rows against the adjacent background.
// Require exact alignment, including when the difference is only one pixel.
func fullTrack(img image.Image, fill image.Rectangle, start int, hi image.Point) bool {
	h := fill.Dy()
	end := hi.X + h/2
	if h%2 != 0 || h > 8 || end-start < 24 {
		return false
	}
	for _, y := range []int{hi.Y - 1, hi.Y} {
		base := neutral(img, start, y)
		bg := neutral(img, start, y-h-3)
		if min(base, bg) < 0 || max(base, bg)-min(base, bg) < 18 {
			return false
		}
		for x := start; x < end+4; x++ {
			v := neutral(img, x, y)
			want := base
			if x == end-1 {
				// The last pixel of a rounded cap may blend with the
				// background. Compare it to its immediate neighbour,
				// still requiring it to be on the track side of the
				// contrast midpoint. Never move the expected boundary.
				if max(v, base)-min(v, base) >= max(v, bg)-min(v, bg) {
					return false
				}
				want = neutral(img, x-1, y)
			} else if x >= end {
				want = bg
			}
			if v < 0 || v < want-7 || v > want+7 {
				return false
			}
		}
	}
	return true
}
