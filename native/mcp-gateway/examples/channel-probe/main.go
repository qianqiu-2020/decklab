// Command channel-probe is a simulated channel adapter. It uses only stdin
// and stdout. The protocol names and USB address are labels for testing.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"io"
	"maps"
	"os"
	"strconv"

	"decklab/mcp-gateway/internal/stationusb"
	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

func main() {
	protocol := flag.String("protocol", "rsp", "simulated protocol (rsp or cmsis-dap)")
	resource := flag.String("resource", "probe-1", "simulated probe identity")
	generation := flag.String("generation", "g1", "simulated attachment generation")
	serial := flag.String("serial", "", "optional simulated board serial")
	usb := flag.String("usb-path", "", "optional simulated USB path")
	flag.Parse()
	if flag.NArg() != 0 || (*protocol != "rsp" && *protocol != "cmsis-dap") ||
		*resource == "" || *generation == "" || *usb != "" && !stationusb.ValidPath(*usb) {
		flag.Usage()
		os.Exit(2)
	}
	identity := object{"resource": *resource, "generation": *generation}
	if *serial != "" {
		identity["serial"] = *serial
	}
	if *usb != "" {
		identity["usb_path"] = *usb
	}
	serve(os.Stdin, os.Stdout, *protocol, identity)
}

func serve(input io.Reader, output io.Writer, protocol string, identity object) {
	in, out := bufio.NewScanner(input), json.NewEncoder(output)
	in.Buffer(nil, 16<<10)
	var session string
	var opened object
	calls := 0
	for step := 1; in.Scan(); step++ {
		value, err := strictjson.Decode(in.Bytes())
		request, _ := value.(object)
		p, ok := request["params"].(object)
		if err != nil || !ok || len(request) != 4 || request["jsonrpc"] != "2.0" || request["id"] != json.Number(strconv.Itoa(step)) {
			return
		}
		sid, _ := p["session_id"].(string)
		target, _ := p["identity"].(object)
		var result object
		switch request["method"] {
		case "link.describe":
			if step != 1 && session == "" || p["version"] != json.Number("1") || len(p) != 1 {
				return
			}
			result = object{"version": 1, "type": "debug", "protocol": protocol, "actions": []string{"status"}, "identity": identity}
		case "link.open":
			if step != 2 || sid == "" || len(p) != 2 || !matches(target, identity) {
				return
			}
			session, opened = sid, target
			result = object{"identity": identity}
		case "link.call":
			args, ok := p["params"].(object)
			id, _ := p["request_id"].(string)
			if session == "" || session != sid || id == "" || !ok || len(p) != 5 || p["action"] != "status" ||
				len(args) != 0 || !matches(target, identity) || !maps.Equal(opened, target) {
				return
			}
			calls++
			result = object{"identity": identity, "output": object{"simulated": true, "protocol": protocol, "calls": calls}}
		case "link.close":
			if session == "" || session != sid || len(p) != 1 {
				return
			}
			result = object{"closed": true}
		default:
			return
		}
		if out.Encode(object{"jsonrpc": "2.0", "id": step, "result": result}) != nil || request["method"] == "link.close" {
			return
		}
	}
}

// In manual mode the collector may supply a board serial even when the
// simulated probe has none. A port-only session intentionally omits it.
func matches(target, identity object) bool {
	for key, value := range target {
		s, ok := value.(string)
		if !ok || s == "" || (key != "serial" || identity[key] != nil) && identity[key] != s {
			return false
		}
	}
	return target["resource"] == identity["resource"] && target["generation"] == identity["generation"] &&
		target["usb_path"] == identity["usb_path"]
}
