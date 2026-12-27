//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationusb"
)

const sampleBoot = "01234567-0123-4567-8901-0123456789ab"

type simulatedCommand struct {
	mode                  string
	sent                  chan string
	count, probes, closed atomic.Int32
}

func (s *simulatedCommand) Engine() string { return "native-adb-shell-v2" }
func (s *simulatedCommand) Run(ctx context.Context, script string, in io.Reader, out, stderr io.Writer) (int, error) {
	s.count.Add(1)
	s.sent <- script
	marker := regexp.MustCompile(`DECKLAB-ADB-[0-9a-f]{24}`).FindString(script)
	io.WriteString(stderr, "stderr")
	switch s.mode {
	case "disconnect":
		io.WriteString(out, "result")
		return -1, io.ErrUnexpectedEOF
	case "cancel", "timed-out":
		<-ctx.Done()
		return -1, ctx.Err()
	case "rejected":
		fmt.Fprintf(out, "\x1e%s:rejected\n", marker)
		return 0, nil
	}
	io.WriteString(out, strings.Repeat("a", 4090))
	io.WriteString(out, "123456789")
	fmt.Fprintf(out, "\x1e%s:", marker)
	io.WriteString(out, "7\n")
	if s.mode == "close-error" {
		return -1, io.ErrUnexpectedEOF
	}
	return 0, nil
}
func (s *simulatedCommand) Close() error { s.closed.Add(1); return nil }
func (s *simulatedCommand) client() *stationadb.Client {
	return &stationadb.Client{
		Listing: func(context.Context) (string, error) { return "a device usb:2-3 transport_id:8\n", nil },
		Identify: func(context.Context, string) (stationadb.Device, error) {
			d := stationadb.Device{Serial: "BOARD-1", BootID: sampleBoot}
			if s.probes.Add(1) > 1 && s.mode == "reboot" {
				d.BootID = "11234567-0123-4567-8901-0123456789ab"
			}
			return d, nil
		},
		ExtraUSB: func(context.Context) ([]string, error) { return nil, nil },
		Generation: func(string) stationusb.Instance {
			id := stationusb.Instance{Address: 3, Node: 4}
			if s.mode == "changed" && s.probes.Load() >= 2 {
				id.Node++
			}
			return id
		},
		Prepare: func(context.Context, stationadb.Device) (stationadb.Channel, error) { return s, nil },
	}
}
func TestRemoteBoardCommand(t *testing.T) {
	for _, mode := range []string{"normal", "cancel", "rejected", "changed", "reboot", "disconnect", "timed-out", "close-error"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			channel := &simulatedCommand{mode: mode, sent: make(chan string, 4)}
			f.s.config.ADB = channel.client()
			args := f.serialArgs(t)
			args["kind"] = "adb-command"
			proof := args["execution_lease"]
			delete(args, "execution_lease")
			f.call(t, "task-start", args, 423)
			if channel.probes.Load() != 0 {
				t.Fatal("looked up before proof")
			}
			args["execution_lease"] = proof
			id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
			sends := int32(1)
			if mode == "reboot" || mode == "changed" {
				sends = 0
			} else {
				select {
				case script := <-channel.sent:
					if !strings.Contains(script, sampleBoot) || !strings.Contains(script, "BOARD-1") || strings.Count(script, "中文") != 1 {
						t.Fatal("unchecked shell")
					}
				case <-time.After(2 * time.Second):
					row := f.call(t, "task?id="+id, nil, 200)["task"].(object)
					t.Fatal("no dispatch", row["state"], row["error"])
				}
			}
			if mode == "cancel" {
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			row := f.waitJob(t, id)
			result, _ := row["result"].(object)
			receipt, _ := result["adb_receipt"].(object)
			switch mode {
			case "normal", "close-error":
				if receipt["boot_id"] != sampleBoot || receipt["lease_generation"] != proof.(object)["generation"] ||
					receipt["reservation_id"] != proof.(object)["id"] {
					t.Fatal("command receipt lost its lease or boot")
				}
				if row["state"] != "completed" || receipt["state"] != "exited" || receipt["exit_code"] != float64(7) || receipt["stderr"] != "stderr" || receipt["stdout_truncated_bytes"] != float64(3) || len(text(receipt, "stdout")) != 4096 || result["cleanup_confirmed"] != true {
					t.Fatal("wrong receipt", row["state"], row["error"], receipt["state"], receipt["exit_code"])
				}
			case "reboot", "changed", "rejected":
				if row["state"] != "failed" || result["cleanup_confirmed"] == false {
					t.Fatal("rejected task lost confirmation", row["state"], row["error"], receipt["state"])
				}
			default:
				if row["state"] == "completed" || result["cleanup_confirmed"] != false || receipt["exit_code"] != nil {
					t.Fatal("lost uncertainty", row["state"], row["error"], receipt["state"])
				}
			}
			probes := channel.probes.Load()
			if f.call(t, "task-start", args, 202)["task"].(object)["id"] != id {
				t.Fatal("different replay")
			}
			args["command"] = "false"
			f.call(t, "task-start", args, 409)
			if channel.count.Load() != sends || channel.closed.Load() != sends || channel.probes.Load() != probes {
				t.Fatal("wrong call count", channel.count.Load(), channel.closed.Load(), channel.probes.Load())
			}
			f.expect(t, "")
		})
	}
}

type recipeCommand struct {
	count   atomic.Int32
	pause   chan struct{}
	started chan struct{}
}

func (c *recipeCommand) Engine() string { return "native-adb-shell-v2" }
func (c *recipeCommand) Close() error   { return nil }
func (c *recipeCommand) Run(ctx context.Context, script string, in io.Reader, out, stderr io.Writer) (int, error) {
	if c.count.Add(1) == 1 && c.pause != nil {
		close(c.started)
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-c.pause:
		}
	}
	marker := regexp.MustCompile(`DECKLAB-ADB-[0-9a-f]{24}`).FindString(script)
	fmt.Fprintf(out, "sample\n\x1e%s:0\n", marker)
	return 0, nil
}
