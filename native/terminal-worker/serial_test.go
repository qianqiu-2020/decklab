package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func bootSession(t *testing.T) *session {
	t.Helper()
	s, err := newSession(request{Kind: "serial", geometry: geometry{Cols: 80, Rows: 24}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.term.Dispose() })
	return s
}

func serialFeed(t *testing.T, s *session, data string) map[string]any {
	t.Helper()
	result, err := s.handle(request{Action: "feed", Data: []byte(data), Off: s.offset + int64(len(data)), Live: true})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func reconnectBoot(t *testing.T, s *session, legacy bool) *session {
	t.Helper()
	state, err := s.handle(request{Action: "snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var saved snapshot
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if legacy {
		saved.Adapter.BootStage = ""
	}
	next := bootSession(t)
	if err := next.restore(saved); err != nil {
		t.Fatal(err)
	}
	if next.offset != s.offset {
		t.Fatalf("restored offset %d, want %d", next.offset, s.offset)
	}
	return next
}

func TestSerialBootHistory(t *testing.T) {
	const rom = "\x00sys: 0x10001200\r\n"
	const spl = "U-Boot SPL 2022.10\r\nDDR training\r\n"
	const loader = "U-Boot 2022.10\r\nStarting kernel ...\r\n"
	const linux = "[    0.000000] Booting Linux on hartid 0\r\nLinux version 6.6\r\n"
	stream := rom + spl + loader + linux + strings.Repeat("kernel output\r\n", 100)
	for _, mode := range []string{"single read", "byte reads", "handoff"} {
		t.Run(mode, func(t *testing.T) {
			s := bootSession(t)
			serialFeed(t, s, "previous shell\r\n")
			switch mode {
			case "single read":
				serialFeed(t, s, stream)
			case "byte reads":
				for i := 0; i < len(stream); i++ {
					serialFeed(t, s, stream[i:i+1])
				}
			case "handoff":
				serialFeed(t, s, rom+spl+strings.Repeat("Waiting\r\n", 40))
				s = reconnectBoot(t, s, false)
				if s.BootStage != "spl" {
					t.Fatalf("lost stage %q outside probe window", s.BootStage)
				}
				serialFeed(t, s, loader+linux)
			}
			if !s.Linux || s.info()["needs_boot_viewport"] != true {
				t.Fatal("first kernel log did not enable the boot viewport")
			}
			serialFeed(t, s, "\x1b[8;42;140tlogin\r\n")
			revision := s.revision
			serialFeed(t, s, "Linux version 6.6\r\n[    0.000000] replay\r\n")
			if s.Phase != "shell" || s.layout() != (geometry{Cols: 140, Rows: 42}) || s.revision != revision {
				t.Fatal("kernel log replay reset shell layout")
			}
			s = reconnectBoot(t, s, false)
			view := observerSnapshot(s.term)
			if bytes.Contains(view, []byte("previous shell")) {
				t.Fatal("previous boot leaked")
			}
			last := -1
			for _, text := range []string{"sys: 0x10001200", "U-Boot SPL", "DDR training", "U-Boot 2022", "Starting kernel", "[    0.000000] Booting", "login"} {
				at := bytes.Index(view, []byte(text))
				if at <= last || bytes.Count(view, []byte(text)) != 1 {
					t.Fatalf("expected %q once in boot order", text)
				}
				last = at
			}
		})
	}
}

func TestSerialFirmwareBootHandoff(t *testing.T) {
	const firmware = "OpenSBI\r\n\x1b[47m\x1b[2J\x1b[50;27HEDK2\x1b[18t\r\nLinux ver"
	const suffix = "sion 6.18.0\r\n\x1b[18t"
	for _, mode := range []string{"single read", "legacy handoff"} {
		t.Run(mode, func(t *testing.T) {
			s := bootSession(t)
			grid := geometry{Cols: 205, Rows: 52}
			if _, err := s.handle(request{Action: "resize", geometry: grid, Presentation: true}); err != nil {
				t.Fatal(err)
			}
			var replies []string
			if mode == "single read" {
				replies = serialFeed(t, s, firmware+suffix)["replies"].([]string)
			} else {
				replies = serialFeed(t, s, firmware)["replies"].([]string)
				if s.Phase != "firmware" || !s.term.IsAltBufferActive() || s.layout() != (geometry{Cols: 80, Rows: 50}) {
					t.Fatal("incorrect firmware screen")
				}
				s = reconnectBoot(t, s, true)
				replies = append(replies, serialFeed(t, s, suffix)["replies"].([]string)...)
			}
			if strings.Join(replies, "") != "\x1b[8;50;80t\x1b[8;52;205t" {
				t.Fatalf("wrong geometry replies: %q", replies)
			}
			if s.Phase != "text" || s.term.IsAltBufferActive() || s.layout() != grid {
				t.Fatal("kernel did not restore text geometry")
			}
			view := string(observerSnapshot(s.term))
			if !strings.Contains(view, "OpenSBI") || strings.Count(view, "Linux ver") != 1 ||
				!strings.Contains(view, "Linux version 6.18.0") || strings.Contains(view, "EDK2") || strings.Contains(view, "\x1b[47m") {
				t.Fatalf("incorrect normal buffer: %q", view)
			}
		})
	}
}

func TestSerialPriorityAndLoaderResize(t *testing.T) {
	for _, before := range []string{"\x1b[8;40;110t", "\x1b[2J\x1b[Hfirmware menu"} {
		for _, banner := range []string{"<6>[    0.000000] Booting Linux on hartid 0", "<4>Linux version 6.18"} {
			s := bootSession(t)
			serialFeed(t, s, "U-Boot 2025.10\r\n"+before+"\r\n"+banner[:2])
			s = reconnectBoot(t, s, true)
			for i := 2; i < len(banner); i++ {
				serialFeed(t, s, banner[i:i+1])
			}
			view := string(observerSnapshot(s.term))
			if s.Phase != "text" || !s.Linux || s.term.IsAltBufferActive() ||
				strings.Count(view, banner) != 1 || !strings.Contains(view, "U-Boot 2025.10") ||
				strings.Contains(view, "firmware menu") {
				t.Fatalf("lost loader or kernel after %q: %q", before, view)
			}
		}
	}
}

func TestSerialNewBootBoundaries(t *testing.T) {
	for _, prefix := range []string{"U-Boot SPL 2024.01", "U-Boot 2024.01", "Linux version 6.6", "\x1b[8;40;120t"} {
		s := bootSession(t)
		serialFeed(t, s, prefix+"\r\nold screen\r\nU-Boot SP")
		s = reconnectBoot(t, s, true)
		serialFeed(t, s, "L 2025.01\r\nnew screen\r\n")
		view := string(observerSnapshot(s.term))
		if strings.Contains(view, "old screen") || !strings.Contains(view, "U-Boot SPL 2025.01") || !strings.Contains(view, "new screen") {
			t.Fatalf("wrong new boot after %q: %q", prefix, view)
		}
	}
	s := bootSession(t)
	serialFeed(t, s, "U-Boot 2023.01\r\nold screen\r\nU-Boot 2024.01\r\n")
	if strings.Contains(string(observerSnapshot(s.term)), "old screen") {
		t.Fatal("repeated U-Boot banner retained the preceding round")
	}
}

func TestSerialInitialTextAndHeldScreen(t *testing.T) {
	s := bootSession(t)
	serialFeed(t, s, "early boot\r\nU-Boot 2024.01\r\nLinux ")
	s = reconnectBoot(t, s, true)
	serialFeed(t, s, "version 6.6\r\n")
	view := string(observerSnapshot(s.term))
	if !strings.Contains(view, "early boot") || !strings.Contains(view, "Linux version 6.6") {
		t.Fatalf("initial output or split banner lost: %q", view)
	}
	s.beginInternal()
	serialFeed(t, s, "hidden output\r\n\x00sys: 0x1\r\n")
	if _, err := s.handle(request{Action: "end_internal"}); err != nil {
		t.Fatal(err)
	}
	view = string(observerSnapshot(s.term))
	if s.internal != nil || strings.Contains(view, "early boot") || strings.Contains(view, "hidden output") ||
		!strings.Contains(view, "sys: 0x1") {
		t.Fatalf("boot restored a stale held screen: %q", view)
	}
	other := bootSession(t)
	serialFeed(t, other, "Linux version 6.6\r\n")
	if strings.Contains(string(observerSnapshot(other.term)), "sys: 0x1") {
		t.Fatal("new connection inherited another session's history")
	}
}
