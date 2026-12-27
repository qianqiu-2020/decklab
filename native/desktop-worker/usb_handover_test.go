package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv("DECKLAB_TEST_HANDOVER_DIR"); dir != "" && len(os.Args) == 6 && os.Args[1] == "-t" {
		if err := os.WriteFile(filepath.Join(dir, "started"), nil, 0600); err != nil {
			os.Exit(2)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(filepath.Join(dir, "eof"), nil, 0600); err != nil {
			os.Exit(2)
		}
		if os.Args[5] == "stalled" {
			time.Sleep(10 * time.Second)
		}
		// Model time for adb to forward EOF and receive the shell's exit.
		time.Sleep(20 * time.Millisecond)
		if err := os.WriteFile(filepath.Join(dir, "forwarded"), nil, 0600); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestUSBRDPHandoverClosesStdinAndReaps(t *testing.T) {
	adb, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"normal", "stalled"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DECKLAB_TEST_HANDOVER_DIR", dir)
			// Do not count the race runtime's exit sleep as ADB work.
			t.Setenv("GORACE", "atexit_sleep_ms=0")
			argv := []string{adb, "-t", "1", "shell", "-T", mode}
			if _, err := startADBHandover(argv, "2"); err != errConfig {
				t.Fatal("accepted an ADB command for a different transport")
			}
			p, err := startADBHandover(argv, "1")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.close)
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("fixture adb did not start")
				}
				time.Sleep(5 * time.Millisecond)
			}

			start := time.Now()
			p.close()
			elapsed := time.Since(start)
			if _, err := os.Stat(filepath.Join(dir, "eof")); err != nil {
				t.Fatal("adb did not receive EOF")
			}
			_, forwardErr := os.Stat(filepath.Join(dir, "forwarded"))
			if mode == "normal" {
				if !p.cmd.ProcessState.Success() || forwardErr != nil {
					t.Fatal("adb did not finish forwarding EOF")
				}
			} else if p.cmd.ProcessState.Success() || !os.IsNotExist(forwardErr) ||
				elapsed < handoverCloseGrace || elapsed > 2*handoverCloseGrace {
				t.Fatalf("stalled adb was not stopped within the close budget after EOF (%s)", elapsed)
			}
		})
	}
}
