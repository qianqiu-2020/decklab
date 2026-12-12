package main

import (
	"image"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

func validClipboard(s string) bool {
	return len(s) <= 65536 && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func validText(s *string) bool {
	return s != nil && utf8.RuneCountInString(*s) <= 1024 && validClipboard(*s)
}

func point(bounds image.Rectangle, x, y *int) bool {
	return x != nil && y != nil && image.Pt(*x, *y).In(bounds)
}

func wheel(steps *int) bool {
	return steps != nil && *steps >= -20 && *steps <= 20 && *steps != 0
}

func (s *session) releaseInput() error {
	if err := s.release(); err != nil {
		return err
	}
	s.buttons = 0
	return nil
}

func (s *session) liveInput(i input) error {
	switch i.Type {
	case "pointer", "wheel":
		if !point(s.frames.bounds(), i.X, i.Y) {
			return errInput
		}
		buttons, steps := s.buttons, 0
		if i.Type == "pointer" {
			if i.Buttons == nil || *i.Buttons < 0 || *i.Buttons > 7 {
				return errInput
			}
			buttons = *i.Buttons
		} else {
			if !wheel(i.Steps) {
				return errInput
			}
			steps = *i.Steps
		}
		if err := s.pointer(*i.X, *i.Y, buttons, steps); err != nil {
			return err
		}
		s.buttons = buttons
		return nil
	case "key":
		if i.Keysym == 0 || i.Down == nil || len(i.Code) > 64 {
			return errInput
		}
		k, err := s.liveKey(i.Code, i.Keysym)
		if err != nil {
			return err
		}
		return s.sendKey(k, *i.Down)
	case "clipboard":
		if i.Text == nil || !validClipboard(*i.Text) {
			return errInput
		}
		return s.writeClipboard(*i.Text)
	case "text":
		if !validText(i.Text) {
			return errInput
		}
		if err := s.releaseInput(); err != nil {
			return err
		}
		return s.text(*i.Text, false)
	}
	return errInput
}

// Reject the complete chord before sending any part of an unsupported key.
func chord(t transport, names []string) error {
	if len(names) < 1 || len(names) > 4 {
		return errInput
	}
	keys := make([]key, len(names))
	for j, name := range names {
		k, err := t.namedKey(name)
		if err != nil {
			return err
		}
		keys[j] = k
	}
	for _, k := range keys {
		if err := t.sendKey(k, true); err != nil {
			return err
		}
	}
	for j := len(keys) - 1; j >= 0; j-- {
		if err := t.sendKey(keys[j], false); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) discrete(action string, i input) error {
	switch action {
	case "key":
		return chord(s.transport, i.Keys)
	case "text", "secret":
		if !validText(i.Text) {
			return errInput
		}
		// Secret input must never travel through clipboard synchronization.
		return s.text(*i.Text, action == "secret")
	case "click", "drag", "scroll":
		bounds := s.frames.bounds()
		if !point(bounds, i.X, i.Y) {
			return errInput
		}
		x, y := *i.X, *i.Y
		if action == "scroll" {
			if !wheel(i.Steps) {
				return errInput
			}
			return s.pointer(x, y, s.buttons, *i.Steps)
		}
		button := map[string]int{"left": 1, "middle": 2, "right": 4}[i.Button]
		if button == 0 || action == "drag" && !point(bounds, i.EndX, i.EndY) {
			return errInput
		}
		if err := s.releaseInput(); err != nil {
			return err
		}
		if err := s.pointer(x, y, 0, 0); err != nil {
			return err
		}
		if err := s.pointer(x, y, button, 0); err != nil {
			return err
		}
		if action == "drag" {
			dx, dy := *i.EndX-x, *i.EndY-y
			n := max(1, min(24, (int(math.Max(math.Abs(float64(dx)), math.Abs(float64(dy))))+7)/8))
			for j := 1; j <= n; j++ {
				x = *i.X + int(math.RoundToEven(float64(dx*j)/float64(n)))
				y = *i.Y + int(math.RoundToEven(float64(dy*j)/float64(n)))
				if err := s.pointer(x, y, button, 0); err != nil {
					return err
				}
				time.Sleep(16 * time.Millisecond)
			}
		}
		return s.pointer(x, y, 0, 0)
	default:
		return errInput
	}
}
