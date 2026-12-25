package stationdesktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
)

func TestInitialWindowNeedsVisibleWizard(t *testing.T) {
	frame := image.NewGray(image.Rect(0, 0, 1280, 800))
	check := func(label string, want bool) {
		t.Helper()
		var raw bytes.Buffer
		if err := png.Encode(&raw, frame); err != nil {
			t.Fatal(err)
		}
		_, err := CheckInitialWindow(Object{"png_base64": base64.StdEncoding.EncodeToString(raw.Bytes())})
		if (err == nil) != want {
			t.Fatal(label, err)
		}
	}
	check("wallpaper", false)
	draw.Draw(frame, image.Rect(128, 16, 1152, 784), image.White, image.Point{}, draw.Src)
	check("unpainted title", false)
	draw.Draw(frame, image.Rect(592, 54, 680, 65), image.NewUniform(color.Gray{Y: 32}), image.Point{}, draw.Src)
	check("centered", true)
	draw.Draw(frame, image.Rect(1140, 0, 1280, 800), image.White, image.Point{}, draw.Src)
	check("offscreen", false)
	frame = image.NewGray(image.Rect(0, 0, 1024, 768))
	check("wrong geometry", false)
}

type initialFixture struct {
	t        *testing.T
	commands []initialSignal
	engine   string
	lost     bool
	issued   int
	secret   string
}

func (c *initialFixture) Engine() string { return c.engine }
func (*initialFixture) Close() error     { return nil }
func (c *initialFixture) Run(_ context.Context, script string, input io.Reader, out, stderr io.Writer) (int, error) {
	c.t.Helper()
	if stderr != io.Discard || strings.Contains(script, c.secret) || strings.Contains(script, "fixture_user") ||
		!strings.Contains(script, "/proc/sys/kernel/random/boot_id") || !strings.Contains(script, "/usr/bin/python3 -I") ||
		len(script) > 0xffff-len("shell,v2,raw:") {
		c.t.Fatal("unexpected transport")
	}
	reader := bufio.NewReader(input)
	origin, err := reader.ReadString('\n')
	if err != nil || strings.Contains(origin, c.secret) {
		c.t.Fatal("invalid opening message")
	}
	for _, event := range c.commands {
		encoded, err := json.Marshal(event)
		if err != nil {
			c.t.Fatal(err)
		}
		// Fragment at arbitrary byte boundaries as a USB channel can do.
		for _, b := range append(encoded, '\n') {
			if _, err = out.Write([]byte{b}); err != nil {
				return -1, err
			}
		}
		if event.Event == "done" || event.Event == "stop" {
			break
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			c.t.Fatal("no response to", event.Event)
		}
		if event.Event == "password" {
			var value string
			if json.Unmarshal([]byte(line), &value) != nil || value != c.secret {
				c.t.Fatal("invalid private response")
			}
			c.issued++
		} else if strings.Contains(line, c.secret) {
			c.t.Fatal("sensitive value in another message")
		}
	}
	if c.lost {
		return -1, io.ErrUnexpectedEOF
	}
	return 0, nil
}
func TestInitialWizardPhases(t *testing.T) {
	device := stationadb.Device{Serial: "fixture", BootID: "01234567-89ab-cdef-0123-456789abcdef"}
	binding := strings.Repeat("b", 64)
	ready := initialSignal{Event: "done", Binding: binding, Reply: &InitialReply{Status: "ready"}}
	saved := initialSignal{Event: "done", Binding: binding, Reply: &InitialReply{Status: "created", UID: "1000", Account: true, Admin: true}}
	final := initialSignal{Event: "done", Binding: binding, Reply: &InitialReply{Status: "finished", UID: "1000", Account: true, Admin: true, Closed: true, Session: "empty"}}
	request := initialSignal{Event: "password", Binding: binding}
	commit := initialSignal{Event: "commit", Binding: binding}
	start := initialSignal{Event: "start", Binding: binding}
	logout := initialSignal{Event: "logout", Binding: binding}
	for _, test := range []string{"success", "existing", "wrong_receiver", "wrong_action", "lost_prepare", "lost_submit", "repeated_secret", "repeated_commit", "repeated_logout", "out_of_order", "access_revoked", "incorrect_zone", "refused_start", "not_native", "blank", "disconnected"} {
		t.Run(test, func(t *testing.T) {
			ch := &initialFixture{t: t, engine: "native-adb-shell-v2", secret: "fixture-" + strings.Repeat("z", 16)}
			var wizard InitialWizard
			pictures, clicks, leaves := 0, 0, 0
			screen := InitialScreen{
				Check: func() error {
					if test == "access_revoked" && ch.issued != 0 {
						return errors.New("expired")
					}
					return nil
				},
				Picture: func() (Mode, error) {
					pictures++
					if test == "blank" {
						return Mode{}, ErrInitialUser
					}
					return Mode{Width: 1280, Height: 800}, nil
				},
				Click: func(x, y int) error {
					clicks++
					if x != 884 || y != 540 {
						t.Fatal("unexpected click")
					}
					return nil
				},
				Leaving: func() error {
					leaves++
					if test == "refused_start" {
						return ErrInitialUser
					}
					return nil
				},
			}
			if test == "not_native" {
				ch.engine = "other"
			}
			ch.commands = []initialSignal{{Event: "visible"}, {Event: "timezone", X: 884, Y: 540}, ready}
			switch test {
			case "lost_prepare":
				ch.lost = true
			case "incorrect_zone":
				ch.commands[1].X++
			case "existing":
				ch.commands = []initialSignal{{Event: "stop"}}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test == "disconnected" {
				cancel()
			}
			reply, err := wizard.Step(ctx, ch, device, screen, "prepare", "fixture_user", "")
			if err != nil || reply.Status != "ready" {
				switch test {
				case "existing", "incorrect_zone", "not_native", "blank", "lost_prepare", "disconnected":
				default:
					t.Fatal("unexpected prepare failure")
				}
				ch.commands = []initialSignal{request}
				if _, err := wizard.Step(t.Context(), ch, device, screen, "submit", "", ch.secret); err == nil || ch.issued != 0 {
					t.Fatal("submitted after stop")
				}
				return
			}
			if pictures != 1 || clicks != 1 {
				t.Fatal("missing visible page")
			}
			ch.commands = []initialSignal{request, commit, saved}
			switch test {
			case "wrong_receiver":
				ch.commands[0].Binding = strings.Repeat("a", 64)
			case "wrong_action":
				ch.commands[0].Event = "unknown"
			case "out_of_order":
				ch.commands = []initialSignal{commit}
			case "repeated_secret":
				ch.commands = []initialSignal{request, request}
			case "repeated_commit":
				ch.commands = []initialSignal{request, commit, commit}
			case "lost_submit":
				ch.lost = true
			}
			_, err = wizard.Step(ctx, ch, device, screen, "submit", "", ch.secret)
			if _, second := wizard.Step(ctx, ch, device, screen, "submit", "", ch.secret); second == nil || ch.issued > 1 {
				t.Fatal("second submission")
			}
			if test == "wrong_receiver" || test == "wrong_action" || test == "out_of_order" {
				if ch.issued != 0 {
					t.Fatal("unverified receiver")
				}
			}
			if test != "success" && test != "repeated_logout" && test != "refused_start" {
				if err == nil || wizard.confirmed {
					t.Fatal("accepted invalid submission")
				}
				return
			}
			if err != nil || ch.issued != 1 {
				t.Fatal("valid submit was rejected")
			}
			ch.commands = []initialSignal{start, logout, final}
			if test == "repeated_logout" {
				ch.commands = []initialSignal{start, logout, logout, final}
			}
			r, err := wizard.Step(ctx, ch, device, screen, "finish", "", "")
			if (err == nil) != (test == "success") || err == nil && r.Session != "empty" || leaves != 1 || pictures != 1 || clicks != 1 {
				t.Fatal("unexpected completion")
			}
			if _, err = wizard.Step(ctx, ch, device, screen, "finish", "", ""); err == nil {
				t.Fatal("second finish")
			}
		})
	}
}
