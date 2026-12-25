package visualframe

import "image"

// ButtonOutlined checks the two horizontal edges of a GNOME focus ring
// against the button fill. Ignore the rounded corners and the label. The
// screen reader can already report the new focus while RDP shows the old one.
func ButtonOutlined(img image.Image, button image.Rectangle) bool {
	if !validFrame(img) || !button.In(img.Bounds()) || button.Dx() < 24 || button.Dy() < 16 {
		return false
	}
	at := pixelReader(img)
	for _, edge := range []int{button.Min.Y, button.Max.Y - 1} {
		step := 1
		if edge != button.Min.Y {
			step = -1
		}
		start, end := button.Min.X+button.Dx()/5, button.Max.X-button.Dx()/5
		marked := 0
		for x := start; x < end; x++ {
			fill := at(x, edge+step*button.Dy()/6)
			if significantChange(at(x, edge), fill) || significantChange(at(x, edge+step), fill) {
				marked++
			}
		}
		if marked*4 < (end-start)*3 {
			return false
		}
	}
	return true
}
