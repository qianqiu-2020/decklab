package stationterm

import (
	"bytes"
	"encoding/base64"
	"os"
	"sync"
	"testing"
)

func installed(t *testing.T) *Engine {
	t.Helper()
	path := os.Getenv("DECKLAB_TEST_TERMINAL_WORKER")
	if path == "" {
		t.Skip("supply the installed terminal worker")
	}
	engine := &Engine{Path: path}
	t.Cleanup(engine.Close)
	return engine
}

func TestTerminalReplaysOnlyWholeChunks(t *testing.T) {
	engine := installed(t)
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Go(func() {
			s := engine.Screen("serial", 80, 24, 20)
			data := []byte{'A' + byte(n), '0', '\r', '\n'}
			s.Feed(data, 4, true)
			view := s.Present(Object{}, 0, 0, true)
			state := view["terminal_state"].(Object)
			version := number(state, "revision")
			if state["managed"] != true || view["terminal_snapshot"] == nil {
				t.Errorf("missing terminal %v", state)
				return
			}
			s.Feed([]byte("next"), 8, true)
			inc := s.Present(Object{}, 4, version, true)
			if inc["data_b64"] != base64.StdEncoding.EncodeToString([]byte("next")) || inc["terminal_snapshot"] != nil {
				t.Error("whole delta missing")
			}
			gap := s.Present(Object{}, 6, version, true)
			if gap["terminal_snapshot"] == nil || gap["terminal_gap"] == nil {
				t.Error("gap did not recover")
			}
			s.Feed(bytes.Repeat([]byte{'x'}, 32), 40, true)
			if s.Present(Object{}, 8, version, true)["terminal_gap"] == nil {
				t.Error("evicted cursor was replayed")
			}
			if !s.Resize(120, 31, true) {
				t.Error("resize failed")
			}
			saved := s.Close()
			restored := engine.Screen("serial", 80, 24, 20)
			if off, ok := restored.Restore(saved); !ok || off != 40 {
				t.Errorf("restore failed at %d (%v)", off, restored.failure)
			}
			restored.Close()
		})
	}
	wg.Wait()
}
func TestTerminalParserExitIsIsolated(t *testing.T) {
	engine := installed(t)
	first := engine.Screen("ssh", 80, 24, 1024)
	first.Feed([]byte("hello"), 5, true)
	engine.mu.Lock()
	p := engine.process
	engine.mu.Unlock()
	if p == nil {
		t.Fatal("worker not running")
	}
	if e := p.cmd.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	<-p.stopped
	first.Feed([]byte("raw"), 8, true)
	raw := first.Present(Object{"data": "raw"}, 5, 0, true)
	if raw["terminal_state"].(Object)["managed"] != false || raw["data"] != "raw" {
		t.Error("lost raw fallback")
	}
	second := engine.Screen("adb", 80, 24, 1024)
	second.Feed([]byte("restarted"), 9, true)
	if second.Present(Object{}, 0, 0, true)["terminal_snapshot"] == nil {
		t.Error("did not isolate a worker exit")
	}
	first.Close()
	second.Close()
}

func TestSerialGrubHistorySurvivesRejoin(t *testing.T) {
	const title = "OpenSBI\r\n\x1b[2J"
	t.Run("clear", func(t *testing.T) {
		testGrubRejoin(t, title+"\x1b[2;10HGNU GRUB  version 2.12\x1b[5;2H|*Desktop\x1b[48;2HBoot in 0s", "Boot in 0s")
	})
	t.Run("scroll then clear", func(t *testing.T) {
		testGrubRejoin(t, title+"\x1b[1;10HGNU GRUB  version 2.12\x1b[5;2H|*Desktop\x1b[48;2HBoot in 0s\x1b[48;2HBooting Desktop\r\n", "Booting Desktop")
	})
}

func testGrubRejoin(t *testing.T, menu, lastLine string) {
	engine := installed(t)
	screen := engine.Screen("serial", 80, 24, 8192)
	const clear = "\x1b[2J\x1b[H\x1b[2JLoading Linux ...\r\n"
	const kernel = "[    0.000000] Booting Linux on hartid 0\r\n"
	var off int64
	feed := func(chunk string) {
		off += int64(len(chunk))
		if replies := screen.Feed([]byte(chunk), off, true); len(replies) != 0 {
			t.Fatalf("unexpected input: %q", replies)
		}
	}
	feed(menu)
	feed(clear)
	rejoin := func() {
		saved := screen.Close()
		screen = engine.Screen("serial", 80, 24, 8192)
		if pos, ok := screen.Restore(saved); !ok || pos != off {
			t.Fatalf("screen restore at %d, expected %d", pos, off)
		}
	}
	rejoin()
	prev, rev := off, number(screen.Metadata(), "revision")
	feed(kernel)
	check := func(pos, revision int64) {
		t.Helper()
		view := screen.Present(Object{}, pos, revision, true)
		snap, ok := view["terminal_snapshot"].(Object)
		if !ok || view["off"] != off || snap["phase"] != "text" || view["data_b64"] != "" {
			t.Fatal("expected a single kernel snapshot with the unchanged UART offset")
		}
		data, err := base64.StdEncoding.DecodeString(snap["data"].(string))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"OpenSBI", "GNU GRUB", "*Desktop", lastLine, "Loading Linux", "Booting Linux"} {
			if bytes.Count(data, []byte(want)) != 1 {
				t.Fatalf("missing or repeated %q in restored view", want)
			}
		}
	}
	check(prev, rev) // an attached viewer crossing the kernel transition
	check(0, 0)      // another viewer joining after it
	rejoin()
	check(0, 0)
	screen.Close()
}
