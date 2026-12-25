package visualframe

import "image"

// EditorLauncher supplies a hint for the GNOME overview. Look for a unique
// blue-topped sheet with an orange pencil, inside the bottom dock and below
// the centered search field. Other themes and ambiguous images have no hint.
func EditorLauncher(data []byte, width, height int) image.Rectangle {
	img, err := decodePNG(data)
	if err != nil || img.Bounds() != image.Rect(0, 0, width, height) {
		return image.Rectangle{}
	}
	at := pixelReader(img)
	header := func(c rgb) bool {
		return c.r < 100 && c.g >= 90 && c.g < 180 && c.b >= 180 && c.b > c.g+40
	}
	var found image.Rectangle
	for y := height * 3 / 4; y < height; y += 2 {
		for x := 0; x < width; x++ {
			if !header(at(x, y)) {
				continue
			}
			left := x
			for x < width && header(at(x, y)) {
				x++
			}
			// Measure the icon from its title strip, not from a known
			// screen size, favorite position or dock order.
			w := x - left
			if w < 20 || w > 128 || w*10 > width || left < w/4 || x+w/4 >= width || y+w >= height {
				continue
			}
			center := image.Pt(left+w/2, y+w*3/5)
			if center.In(found) || !editorIcon(at, center, w) || !overviewSearch(at, width, height, w) {
				continue
			}
			if !found.Empty() {
				return image.Rectangle{}
			}
			found = image.Rect(-w/2, -w/2, w/2, w/2).Add(center)
		}
	}
	return found
}

func editorIcon(at func(int, int) rgb, p image.Point, w int) bool {
	for _, side := range []int{-1, 1} {
		// Dark dock outside, light paper on both sides of the diagonal.
		edge := at(p.X+side*w*3/5, p.Y)
		paper := at(p.X+side*w/3, p.Y+side*w/3)
		if max(edge.r, edge.g, edge.b) > 108 || min(paper.r, paper.g, paper.b) < 190 {
			return false
		}
	}
	for _, delta := range []int{-w / 5, 0, w / 5} {
		c := at(p.X+delta, p.Y-delta)
		if c.r < 200 || c.g < 75 || c.g > 190 || c.b > 130 || int(c.g)-int(c.b) < 50 {
			return false
		}
	}
	return true
}

func overviewSearch(at func(int, int) rgb, width, height, w int) bool {
	// Require a raised neutral field in the top center, with a darker
	// background to either side. A launcher by itself can be a search hit.
	mid, rows := width/2, 0
	for y := 0; y < height/5; y++ {
		c := at(mid, y)
		if c.r < 45 || c.r > 120 || max(c.r, c.g, c.b)-min(c.r, c.g, c.b) > 18 ||
			absDiff(at(mid-3*w, y).r, c.r) > 10 || absDiff(at(mid+3*w, y).r, c.r) > 10 ||
			at(mid-5*w, y).r > c.r-15 || at(mid+5*w-1, y).r > c.r-15 {
			rows = 0
			continue
		}
		rows++
		if rows >= w/5 {
			return true
		}
	}
	return false
}
