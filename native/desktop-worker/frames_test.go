package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"
)

func paint(t *testing.T, f *frames, w, h int, r image.Rectangle, gen uint64, c color.RGBA) {
	t.Helper()
	if err := f.paint(w, h, r, gen, func(dst *image.RGBA, area image.Rectangle) {
		for y := area.Min.Y; y < area.Max.Y; y++ {
			for x := area.Min.X; x < area.Max.X; x++ {
				dst.SetRGBA(x, y, c)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
}
func pixel(t *testing.T, event object, width, height int, want color.RGBA) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(event["png_base64"].(string))
	if err != nil {
		t.Fatal(err)
	}
	im, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if im.Bounds() != image.Rect(0, 0, width, height) || color.RGBAModel.Convert(im.At(0, 0)) != want {
		t.Fatal("incorrect image bounds or color", im.Bounds(), im.At(0, 0))
	}
}

func TestStreamCoalescesChangesAndResetsOnHandover(t *testing.T) {
	f := newFrames()
	out := make(chan object)
	go f.stream(func(o object) error {
		select {
		case out <- o:
			return nil
		case <-time.After(time.Second):
			return errClosed
		}
	})
	next := func() object {
		t.Helper()
		select {
		case value := <-out:
			return value
		case <-time.After(time.Second):
			t.Fatal("missing frame")
		}
		return nil
	}
	blue := color.RGBA{48, 144, 224, 255}
	red := color.RGBA{175, 4, 5, 255}
	paint(t, f, 20, 12, image.Rect(1, 1, 2, 2), 1, blue)
	if floor, err := f.live(true); err != nil || floor != 0 {
		t.Fatal(floor, err)
	}
	first := next()
	if first["generation"] != uint64(1) || first["reset"] != true {
		t.Fatal("no initial reset")
	}
	pixel(t, first, 20, 12, blue)
	paint(t, f, 20, 12, image.Rect(2, 4, 5, 8), 1, red)
	diff := next()
	if diff["x"] != 2 || diff["y"] != 4 || diff["reset"] != false {
		t.Fatal("wrong delta")
	}
	pixel(t, diff, 3, 4, red)
	f.resync()
	pixel(t, next(), 20, 12, blue)
	paint(t, f, 20, 12, image.Rect(3, 3, 4, 4), 2, red)
	replaced := next()
	if replaced["generation"] != uint64(2) || replaced["reset"] != true {
		t.Fatal("stale generation")
	}
	pixel(t, replaced, 20, 12, red)
	if _, err := f.live(false); err != nil {
		t.Fatal(err)
	}
	paint(t, f, 10, 24, image.Rect(0, 0, 10, 24), 3, blue)
	s, err := f.screenshot()
	if err != nil || s["generation"] != uint64(3) {
		t.Fatal("wrong screenshot")
	}
	pixel(t, s, 10, 24, blue)
	floor, err := f.live(true)
	if err != nil || floor != uint64(4) {
		t.Fatal(floor, err)
	}
	updated := next()
	if updated["sequence"].(uint64) <= floor || updated["reset"] != true {
		t.Fatal("lost restart")
	}
	pixel(t, updated, 10, 24, blue)
	f.close()
	if next()["type"] != "closed" {
		t.Fatal("missing close event")
	}
	if _, err = f.screenshot(); err == nil {
		t.Fatal("read disconnected display")
	}
}

func TestRejectInvalidFrames(t *testing.T) {
	f := newFrames()
	for _, size := range [][2]int{{8193, 1}, {1, 8193}, {8192, 8192}, {0, 0}, {1, 1}} {
		if f.paint(size[0], size[1], image.Rect(0, 0, 2, 2), 0, nil) == nil {
			t.Fatal("bad frame accepted", size)
		}
	}
}
