package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"sync"
	"time"
)

const maxFrame = 8 << 20

var errClosed = errors.New("desktop connection ended")
var errFrame = errors.New("invalid desktop frame")

// The producer never waits for PNG encoding or the IPC consumer. While the
// encoder is busy we merge dirty rectangles into one update, including the
// entire screen after a resize or a request to resynchronize.
type frames struct {
	mu                                            sync.Mutex
	image                                         *image.RGBA
	changed                                       chan struct{}
	dirty                                         image.Rectangle
	updated                                       float64
	epoch, sequence, generation, nativeGeneration uint64
	active, reset, closed                         bool
}

func newFrames() *frames { return &frames{changed: make(chan struct{}, 1)} }

func (f *frames) notify() {
	select {
	case f.changed <- struct{}{}:
	default:
	}
}

func validSize(w, h int) bool {
	return w > 0 && h > 0 && w <= 8192 && h <= 8192 && w*h <= 32<<20
}

// paint copies pixels that belong to the transport. The RDP bridge only
// permits access to its framebuffer for the duration of its callback.
func (f *frames) paint(w, h int, box image.Rectangle, generation uint64, fill func(*image.RGBA, image.Rectangle)) error {
	if !validSize(w, h) || box.Empty() || !box.In(image.Rect(0, 0, w, h)) {
		return errFrame
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return errClosed
	}
	initial := f.image == nil
	if initial || f.image.Bounds() != image.Rect(0, 0, w, h) || f.nativeGeneration != generation {
		f.image = image.NewRGBA(image.Rect(0, 0, w, h))
		f.generation++
		f.dirty = image.Rectangle{}
		f.reset = true
		box = f.image.Bounds()
	}
	fill(f.image, box)
	f.updated = float64(time.Now().UnixMicro()) / 1e6
	f.nativeGeneration = generation
	if f.active {
		f.dirty = f.dirty.Union(box)
	}
	if initial || f.active {
		f.notify()
	}
	return nil
}

func (f *frames) close() {
	f.mu.Lock()
	if !f.closed {
		f.closed = true
		f.active = false
		f.notify()
	}
	f.mu.Unlock()
}

func (f *frames) bounds() image.Rectangle {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.image == nil {
		return image.Rectangle{}
	}
	return f.image.Bounds()
}

func (f *frames) live(on bool) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.image == nil {
		return 0, errClosed
	}
	f.epoch++
	f.active = on
	f.reset = on
	f.dirty = image.Rectangle{}
	if on {
		f.dirty = f.image.Bounds()
		f.notify()
	}
	return f.sequence, nil
}

func (f *frames) resync() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active && !f.closed && f.image != nil {
		f.epoch++
		f.dirty = f.image.Bounds()
		f.reset = true
		f.notify()
	}
}

func (f *frames) copy(r image.Rectangle) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(out, out.Bounds(), f.image, r.Min, draw.Src)
	return out
}

type pngBuffer struct{ bytes.Buffer }

func (b *pngBuffer) Write(p []byte) (int, error) {
	if len(p) > maxFrame-b.Len() {
		return 0, errFrame
	}
	return b.Buffer.Write(p)
}

func encodePNG(im *image.RGBA) (string, error) {
	var buf pngBuffer
	if err := png.Encode(&buf, im); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func (f *frames) screenshot() (object, error) {
	f.mu.Lock()
	if f.closed || f.image == nil {
		f.mu.Unlock()
		return nil, errClosed
	}
	im, updated, native := f.copy(f.image.Bounds()), f.updated, f.nativeGeneration
	f.mu.Unlock()
	encoded, err := encodePNG(im)
	if err != nil {
		return nil, err
	}
	resp := object{"png_base64": encoded, "source_updated_at": updated}
	if native != 0 {
		resp["generation"] = native
	}
	return resp, nil
}

func (f *frames) stream(emit func(object) error) {
	for range f.changed {
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			_ = emit(object{"type": "closed", "reason": errClosed.Error()})
			return
		}
		if !f.active || f.dirty.Empty() {
			f.mu.Unlock()
			continue
		}
		full, area, reset := f.image.Bounds(), f.dirty, f.reset
		if reset {
			area = full
		}
		im, updated, generation, epoch := f.copy(area), f.updated, f.generation, f.epoch
		f.dirty = image.Rectangle{}
		f.reset = false
		f.mu.Unlock()
		encoded, err := encodePNG(im)
		if err != nil {
			f.close()
			continue
		}
		f.mu.Lock()
		if f.closed || !f.active || f.epoch != epoch || f.generation != generation {
			f.mu.Unlock()
			continue
		}
		f.sequence++
		sequence := f.sequence
		f.mu.Unlock()
		err = emit(object{"type": "frame", "sequence": sequence, "generation": generation, "reset": reset,
			"width": full.Dx(), "height": full.Dy(), "rect_width": area.Dx(), "rect_height": area.Dy(),
			"x": area.Min.X, "y": area.Min.Y, "source_updated_at": updated, "mime": "image/png", "png_base64": encoded})
		if err != nil {
			f.close()
			return
		}
	}
}
