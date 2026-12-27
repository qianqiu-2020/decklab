//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

// The simulated board shell has its own PATH. Exercise both the digest
// and the tool-free protocols even on hosts without GNU coreutils.
func frameShell(t *testing.T, width uint16, portable bool) (testPort, string) {
	t.Helper()
	peer, dir := inputShell(t, width, portable)
	if runtime.GOOS == "darwin" && !portable {
		peer.feed(t, `sha256sum() { /usr/bin/shasum -a 256 "$@"; }`+"\r")
		readInputPrompt(t, peer)
	}
	return peer, dir
}

func TestSerialInputInteractiveDelivery(t *testing.T) {
	for _, scenario := range []string{"sha", "portable", "altered", "continuation", "ack-lost", "wrong-prefix", "cancel", "portable-damage"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			f.a.write.Lock()
			defer f.a.write.Unlock()
			f.a.newline = "\r"
			portable := strings.HasPrefix(scenario, "portable")
			peer, dir := frameShell(t, 40, portable)
			c := console{a: f.a, guard: func(ctx context.Context) error { return ctx.Err() }}
			link := c.inputLink(false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			timeout := 8 * time.Second
			ok := scenario == "sha" || scenario == "portable"
			if !ok {
				timeout = 1500 * time.Millisecond
			}
			cmd := "printf %s 'fixture' > sentinel\nprintf '%s\\n' ready\n# " + strings.Repeat("ABC", 120)
			done := make(chan error, 1)
			go func() {
				got, err := link.Eval(ctx, cmd, timeout)
				if err == nil && strings.TrimSpace(got) != "ready" {
					err = errors.New("fixture reply missing")
				}
				done <- err
			}()
			var first string
			var count, maxLen int
			for {
				line := f.readWire(t, "", "\r")
				count++
				maxLen = max(maxLen, len(line)-1)
				if len(line) > 256 || strings.Count(line, "\r") != 1 {
					t.Fatal("more than one short line", count, len(line))
				}
				trigger := line == stationshell.RunTransfer+"\r"
				if trigger && !ok {
					t.Fatal("unconfirmed input executed")
				}
				if !trigger && strings.Contains(line, "eval ") {
					t.Fatal("early execution")
				}
				if count == 2 {
					if !strings.Contains(line, "__decklab_") || strings.Contains(line, "|sha256sum") == portable {
						t.Fatal("missing assignment or wrong verification protocol")
					}
					switch scenario {
					case "altered":
						// The shell may still run printf and return PS1 after
						// corruption. An echo and a prompt alone prove nothing.
						b := []byte(line)
						b[12], b[54], b[83] = 0xb1, 0xe6, 0xb6
						line = string(b)
					case "portable-damage":
						line = strings.Replace(line, "printf", "xriNtf", 1)
					case "continuation":
						line = strings.Replace(line, "';", ";", 1)
					}
				}
				peer.feed(t, line)
				answer := readInputPrompt(t, peer)
				if count == 1 {
					first = answer
				}
				if count == 2 && !ok {
					switch scenario {
					case "ack-lost":
						answer = line + "\nfixture# "
					case "wrong-prefix":
						answer = first
					case "cancel":
						cancel()
					case "continuation":
						if !strings.HasSuffix(answer, "cont> ") {
							t.Fatal("expected continuation prompt")
						}
					case "altered":
						if !strings.HasSuffix(answer, "fixture# ") {
							t.Fatal("expected PS1")
						}
					}
					f.v.feed(t, answer)
					break
				}
				f.v.feed(t, answer)
				if trigger {
					break
				}
				if count > 40 {
					t.Fatal("unexpected frame length")
				}
			}
			err := <-done
			data, statErr := os.ReadFile(filepath.Join(dir, "sentinel"))
			if ok {
				if err != nil || statErr != nil || string(data) != "fixture" {
					t.Fatal("complete transfer", err, statErr)
				}
			} else {
				if err == nil || !os.IsNotExist(statErr) {
					t.Fatal("unconfirmed frame accepted")
				}
				switch scenario {
				case "altered", "portable-damage":
					if err.Error() != stationtask.SerialInputMismatch {
						t.Fatal(err)
					}
				case "ack-lost", "continuation", "wrong-prefix":
					if err.Error() != stationtask.SerialInputCheckTimeout {
						t.Fatal(err)
					}
				case "cancel":
					if !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				}
				if _, err := link.Eval(t.Context(), "echo unsafe", time.Second); err == nil {
					t.Fatal("accepted follow-up after lost check")
				}
			}
			t.Logf("sent %d lines, longest %d bytes", count, maxLen)
			f.expect(t, "")
		})
	}
}

func TestSerialInputPrepareMismatch(t *testing.T) {
	f := apiStation(t, false)
	source := f.stageNamed(t, "titanx-case-script", bytes.Repeat([]byte("#"), 1348))
	a := f.serialArgs(t)
	a["command"], a["stdin_artifact"] = "file='/tmp/shell-cases/sample.sh'\ncat > \"$file\"", source["id"]
	a["titanx"] = object{"job_id": "fixture", "command_id": "stage", "case_code": "SAMPLE", "round": 1}
	id := f.submitFile(t, a)
	f.readWire(t, id, "\r")
	f.v.feed(t, "\r\nfixture# ")
	peer, _ := frameShell(t, 80, false)
	for index := 0; index < 2; index++ {
		line := f.readWire(t, id, "\r")
		if index == 1 {
			b := []byte(line)
			b[12], b[54], b[83] = 0xb1, 0xe6, 0xb6
			line = string(b)
		}
		peer.feed(t, line)
		f.v.feed(t, readInputPrompt(t, peer))
	}
	row := f.waitJob(t, id)
	rc := child(row, "result", "serial_receipt")
	p := child(row, "progress")
	if row["state"] != "failed" || row["outcome"] != "unknown" || row["error"] != stationtask.SerialInputMismatch || p["phase"] != "checking" || p["done"] != float64(0) || p["total"] != float64(1348) || rc["exit_code"] != nil || rc["started_at"] != nil || rc["stdin_transfer"] != nil || rc["state"] != "input-unconfirmed" || child(row, "result")["cleanup_confirmed"] != false {
		t.Fatal("lost staging failure", row["state"], row["outcome"], row["error"], rc["state"], p["phase"])
	}
	if f.submitFile(t, a) != id {
		t.Fatal("replaced original task")
	}
	lease := object{"serial": f.a.serial(), "scope": "board", "connection_id": f.a.id, "client_id": a["client_id"], "execution_lease": a["execution_lease"]}
	f.call(t, "input-release", lease, 423)
	f.expect(t, "")
}
