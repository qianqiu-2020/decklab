package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	xterm "github.com/gitpod-io/xterm-go"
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

func TestSerialGrubScrollback(t *testing.T) {
	const menu = "\x1b[2J\x1b[02;20HGNU GRUB  version 2.12" +
		"\x1b[36;44m\x1b[04;02H/--------------------------\\" +
		"\x1b[05;02H|\x1b[1;37;44m*Debian GNU/Linux\x1b[0;36;44m\x1b[05;29H|" +
		"\x1b[06;02H| Advanced options\x1b[06;29H|\x1b[07;02H| Firmware settings\x1b[07;29H|" +
		"\x1b[0m\x1b[?25l\x1b[48;01HBoot in 1s\x1b[48;01HBoot in 0s\x1b[05;28H"
	const clear = "\x1b[?25h\x1b[0;30;40m\x1b[2J\x1b[01;01H\x1b[2J\x1b[04D\x1b[0;37;40m"
	const loading = "  Booting `Debian GNU/Linux'\r\n\r\nLoading Linux 6.18 ...\r\nLoading initial ramdisk ...\r\n"
	const linux = "[    0.000000] Booting Linux on hartid 0\r\n"
	const early = "OpenSBI\r\n\x1b[2J\x1b[50;1HUEFI prompt\r\n"
	for _, mode := range []string{"packet", "bytes", "before clear", "after clear", "no clear"} {
		t.Run(mode, func(t *testing.T) {
			s := bootSession(t)
			grid := geometry{Cols: 136, Rows: 42}
			if _, err := s.handle(request{Action: "resize", geometry: grid, Presentation: true}); err != nil {
				t.Fatal(err)
			}
			feed := func(chunk string) {
				if replies := serialFeed(t, s, chunk)["replies"].([]string); len(replies) != 0 {
					t.Fatalf("unexpected terminal response: %q", replies)
				}
			}
			stream := early + menu + clear + loading + linux
			switch mode {
			case "packet":
				feed(stream)
			case "bytes":
				for i := range len(stream) {
					feed(stream[i : i+1])
				}
			case "no clear":
				feed(early + menu + "\x1b[48;11H\r\n" + linux[:8])
				feed(linux[8:])
			default:
				feed(early + menu)
				if mode == "before clear" {
					s = reconnectBoot(t, s, false)
				}
				feed(clear)
				if mode == "after clear" {
					s = reconnectBoot(t, s, false)
				}
				feed(loading + linux[:6])
				feed(linux[6:])
			}
			current := s.term.NormalBuffer()
			if top := current.Lines.Get(current.YBase).TranslateToString(true, 0, -1); top != strings.TrimSpace(linux) {
				t.Fatalf("menu should be above the live kernel screen, got %q", top)
			}
			feed(strings.Repeat("kernel output\r\n", 65))
			s = reconnectBoot(t, s, false)
			if s.term.IsAltBufferActive() || s.Phase != "text" || s.layout() != grid || s.term.IsCursorHidden() {
				t.Fatal("menu state leaked into the kernel")
			}
			buf := s.term.NormalBuffer()
			var lines []string
			for i := 0; i < buf.YBase; i++ {
				lines = append(lines, buf.Lines.Get(i).TranslateToString(true, 0, -1))
			}
			text := strings.Join(lines, "\n")
			want := []string{"OpenSBI", "GNU GRUB", "|*Debian GNU/Linux", "| Advanced options", "| Firmware settings", "Boot in 0s"}
			if mode != "no clear" {
				want = append(want, "Booting `Debian", "Loading Linux", "Loading initial ramdisk")
			}
			last := -1
			for _, token := range append(want, strings.TrimSpace(linux)) {
				at := strings.Index(text, token)
				if at <= last || strings.Count(text, token) != 1 {
					t.Fatalf("expected %q once in boot order, got %q", token, text)
				}
				last = at
			}
			if strings.Contains(text, "Boot in 1s") || strings.Contains(text, "UEFI prompt") || strings.Count(text, "[    0.") != 1 {
				t.Fatalf("stale screen or partial kernel prefix in %q", text)
			}
			for i, line := range lines {
				if strings.Contains(line, "*Debian") {
					cell := buf.Lines.Get(i).LoadCell(2, xterm.NewCellData())
					if cell.IsBold() == 0 || cell.GetBgColor() != 4 || !strings.HasPrefix(lines[i-3], "                   GNU GRUB") {
						t.Fatal("lost menu geometry or selection colors")
					}
				}
				if strings.Contains(line, "Booting Linux") && !buf.Lines.Get(i).LoadCell(0, xterm.NewCellData()).IsBgDefault() {
					t.Fatal("kernel line inherited firmware background")
				}
			}
		})
	}
}

func TestSerialGrubTitleScroll(t *testing.T) {
	const menu = "OpenSBI\r\n\x1b[2J\x1b[1;10HGNU GRUB  version 2.12\x1b[5;2H|*Desktop\x1b[48;2HBoot in 0s"
	const boot = "\x1b[48;2HBooting Desktop\r\n"
	const clear = "\x1b[2J\x1b[H\x1b[2J"
	const loading = "Loading Linux ...\r\n"
	const kernel = "[    0.000000] Booting Linux on hartid 0\r\n"
	for _, mode := range []string{"packet", "bytes", "handoff", "no clear", "colored no clear"} {
		t.Run(mode, func(t *testing.T) {
			s := bootSession(t)
			switch mode {
			case "packet":
				serialFeed(t, s, menu+boot+clear+loading+kernel)
			case "bytes":
				for _, c := range []byte(menu + boot + clear + loading + kernel) {
					serialFeed(t, s, string(c))
				}
			case "handoff":
				serialFeed(t, s, menu+boot)
				s = reconnectBoot(t, s, false)
				serialFeed(t, s, clear+loading+kernel)
			case "no clear":
				serialFeed(t, s, menu+boot+loading+kernel)
			case "colored no clear":
				serialFeed(t, s, menu+"\x1b[48;2H\x1b[44m\x1b[KBooting Desktop\x1b[0m\r\n"+loading+kernel)
			}
			s = reconnectBoot(t, s, false)
			view := string(observerSnapshot(s.term))
			for _, label := range []string{"OpenSBI", "GNU GRUB", "*Desktop", "Booting Desktop", "Loading Linux", "Booting Linux"} {
				if strings.Count(view, label) != 1 {
					t.Fatalf("expected %q once after scroll, got %q", label, view)
				}
			}
		})
	}
}

func TestSerialGrubMenuScope(t *testing.T) {
	const clear = "\x1b[2J\x1b[H"
	const title = "\x1b[2;10HGNU GRUB  version 2.12\x1b[5;1H"
	const menu = clear + title + "|*First"
	const linux = "\r\nLinux version 6.18\r\n"
	for name, stream := range map[string]string{
		"editor scroll": clear + "\x1b[1;1HGNU GRUB\x1b[5;1Hedit commands\x1b[48;1H\r\n" + clear + linux,
		"shell scroll":  linux + "\x1b[?1049h\x1b[1;1HGNU GRUB\x1b[5;1H|*Other\x1b[24;1H\r\n\x1b[?1049l" + linux,
		"firmware":      clear + "Setup\x1b[5;1H|*Other" + clear + linux,
		"editor":        clear + title + "edit commands" + clear + linux,
		"masked input":  clear + title + "******" + clear + linux,
		"new boot":      menu + clear + "\x00sys: 0x1" + linux,
		"application":   linux + "\x1b[?1049h" + menu + clear + "\x1b[?1049l" + linux,
	} {
		t.Run(name, func(t *testing.T) {
			s := bootSession(t)
			serialFeed(t, s, stream)
			view := string(observerSnapshot(s.term))
			if s.GrubMenu != "" || !strings.Contains(view, "Linux version") ||
				strings.Contains(view, "GNU GRUB") || strings.Contains(view, "Other") {
				t.Fatalf("saved unrelated screen: %q", view)
			}
		})
	}
	t.Run("last menu only", func(t *testing.T) {
		s := bootSession(t)
		serialFeed(t, s, menu+"\x1b[40m"+clear+title+"│*第二项\x1b[0m"+clear+clear+linux)
		view := string(observerSnapshot(s.term))
		if strings.Count(view, "GNU GRUB") != 1 || !strings.Contains(view, "第二项") ||
			strings.Contains(view, "First") || s.GrubMenu != "" {
			t.Fatalf("wrong final menu: %q", view)
		}
	})
}

func TestSerialGrubRestoredFrame(t *testing.T) {
	s := bootSession(t)
	if _, err := s.handle(request{Action: "resize", geometry: geometry{Cols: 140, Rows: 30}, Presentation: true}); err != nil {
		t.Fatal(err)
	}
	serialFeed(t, s, "\x1b[40m\x1b[2J\x1b[2;10HGNU GRUB\x1b[5;1H|*Desktop\x1b[2J")
	s = reconnectBoot(t, s, false)
	serialFeed(t, s, "\r\nLinux version 6.18\r\n")
	// Retain the 80-column background of the menu, not the larger shell grid.
	line := s.term.NormalBuffer().Lines.Get(1)
	if !strings.Contains(line.TranslateToString(true, 0, -1), "GNU GRUB") ||
		line.LoadCell(79, xterm.NewCellData()).IsBgDefault() || !line.LoadCell(80, xterm.NewCellData()).IsBgDefault() {
		t.Fatal("wrong menu background width")
	}
	for _, bad := range []string{"\x1b[6n\r\n", "\x1b[2J\r\n", strings.Repeat("x", maxGrubMenu) + "\r\n"} {
		if validGrubMenu(bad) {
			t.Fatal("accepted a control sequence or oversized menu")
		}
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
