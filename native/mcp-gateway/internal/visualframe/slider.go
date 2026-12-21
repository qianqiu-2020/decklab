package visualframe

import "image"

// SliderFill finds a single thin, coloured horizontal track close to the
// handle in the original PNG. Allow space for the knob and pointer offset
// when locating a track, never when comparing its two end positions.
func SliderFill(data []byte, width, height, x, y int) image.Rectangle {
	img, err := decodePNG(data)
	if err != nil || img.Bounds() != image.Rect(0, 0, width, height) || !image.Pt(x, y).In(img.Bounds()) {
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
