// Package stationcli adapts command-line arguments to the same station API
// as the gateway. It never opens a physical port or the station registry.
package stationcli

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationlease"
)

type fields = stationapi.Object
type options map[string]string
type invocation struct {
	action string
	options
	partitions []fields
	help       bool
}

func key(name string) string             { return strings.ReplaceAll(strings.TrimPrefix(name, "--"), "-", "_") }
func (o options) has(k string) bool      { _, ok := o[k]; return ok }
func (o options) integer(k string) int64 { i, _ := strconv.ParseInt(o[k], 10, 64); return i }
func (o options) timeout(k string) time.Duration {
	n, _ := strconv.ParseFloat(o[k], 64)
	return max(1, time.Duration(n*float64(time.Second)))
}
func (o options) values(names ...string) fields {
	f := fields{}
	for _, k := range names {
		if o.has(k) {
			f[k] = o[k]
		}
	}
	return f
}

func (c *invocation) defaults() {
	for _, arg := range commands[c.action].options {
		if arg.fallback != "" {
			c.options[key(arg.name)] = arg.fallback
		}
	}
	if c.action != "" {
		return
	}
	for _, k := range []string{"url", "actor", "token", "ssh_user", "ssh_password"} {
		name := strings.ToUpper(k)
		if strings.HasPrefix(name, "SSH_") {
			name += "_OVERRIDE"
		}
		for _, prefix := range []string{"DECKLAB_", "SERIALD_"} {
			if v, ok := os.LookupEnv(prefix + name); ok {
				c.options[k] = v
				break
			}
		}
	}
}

func (c *invocation) usage(w io.Writer) {
	spec := commands[c.action]
	fmt.Fprintf(w, "Usage: decklabctl [options] %s\n%s\n", c.action, spec.description)
	for _, opt := range spec.options {
		name := opt.name
		if strings.HasPrefix(name, "--") && opt.kind != "flag" {
			name += " VALUE"
		}
		if opt.kind == "partition" {
			name = "--partition STORAGE PARTITION ARTIFACT"
		}
		if !opt.required {
			name = "[" + name + "]"
		}
		help := opt.help
		if opt.fallback != "" {
			help += " (default " + opt.fallback + ")"
		}
		if opt.choices != "" {
			help += " (" + opt.choices + ")"
		}
		fmt.Fprintf(w, "  %-30s %s\n", name, help)
	}
	if c.action != "" {
		return
	}
	keys := make([]string, 0, len(commands))
	for k := range commands {
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	fmt.Fprintln(w, "Commands")
	for _, k := range keys {
		fmt.Fprintf(w, "  %-27s %s\n", k, commands[k].description)
	}
}

func (o option) validate(value string) error {
	bad := fmt.Errorf("invalid value for %s", o.name)
	if o.choices != "" && !slices.Contains(strings.Fields(o.choices), value) {
		return bad
	}
	switch o.kind {
	case "positive_timeout":
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || !(f > 0 && f <= 3600) || math.IsNaN(f) {
			return errors.New("timeout must be greater than 0 and at most 3600 seconds")
		}
	case "int", "nonnegative":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || o.kind == "nonnegative" && n < 0 {
			return bad
		}
	}
	return nil
}

func (c *invocation) parse(args []string) error {
	c.options = options{}
	c.defaults()
	literal := false
	for len(args) > 0 {
		word := args[0]
		args = args[1:]
		if !literal && (word == "-h" || word == "--help") {
			c.help = true
			return nil
		}
		if !literal && word == "--" {
			literal = true
			continue
		}
		positional := literal || !strings.HasPrefix(word, "--")
		if c.action == "" && positional {
			if _, ok := commands[word]; !ok || word == "" {
				return errors.New("unknown command")
			}
			c.action = word
			c.defaults()
			continue
		}
		name, inline, split := strings.Cut(word, "=")
		var arg option
		for _, opt := range commands[c.action].options {
			flag := strings.HasPrefix(opt.name, "--")
			if !positional && flag && opt.name == name || positional && !flag && !c.has(key(opt.name)) {
				arg = opt
				break
			}
		}
		if arg.name == "" {
			return errors.New("unexpected argument")
		}
		k := key(arg.name)
		switch arg.kind {
		case "flag":
			if split {
				return fmt.Errorf("%s does not accept a value", arg.name)
			}
			c.options[k] = "true"
		case "partition":
			if split || len(args) < 3 {
				return errors.New("--partition requires STORAGE PARTITION ARTIFACT")
			}
			for _, v := range args[:3] {
				if strings.HasPrefix(v, "--") {
					return errors.New("incomplete --partition")
				}
			}
			c.partitions = append(c.partitions, fields{"storage": args[0], "partition": args[1], "artifact_id": args[2]})
			args = args[3:]
		default:
			value := inline
			if positional {
				value = word
			} else if !split {
				if len(args) == 0 || strings.HasPrefix(args[0], "--") {
					return fmt.Errorf("%s requires a value", arg.name)
				}
				value, args = args[0], args[1:]
			}
			if err := arg.validate(value); err != nil {
				return err
			}
			c.options[k] = value
		}
	}
	if c.action == "" {
		return errors.New("a command is required")
	}
	for _, opt := range commands[c.action].options {
		if opt.required && !c.has(key(opt.name)) && !(opt.kind == "partition" && len(c.partitions) > 0) {
			return fmt.Errorf("%s is required", opt.name)
		}
	}
	if c.action == "flash-plan" && !c.has("verify") {
		c.options["verify"] = stationflash.DefaultVerification(c.options["mode"], "if-supported")
	}
	if c.action == "send" && c.has("file") == c.has("text") {
		return errors.New("use exactly one of --text or --file")
	}
	if c.action == "input-owner" && c.has("session_name") && !stationlease.ValidSessionName(c.options["channel"], c.options["session_name"]) {
		return errors.New("--session-name requires --channel adb or ssh and a valid session name")
	}
	if c.action == "task-start" && c.has("new_session") && c.options["kind"] != "ssh-connect" {
		return errors.New("--new-session requires ssh-connect")
	}
	if c.action == "task-start" {
		if c.has("request_id") && c.options["request_id"] == "" {
			return errors.New("--request-id cannot be empty")
		}
		if c.options["kind"] == "hardware-driver" {
			if err := stationapi.ValidateDriverTask(c.options["driver_action"], c.options["wiring_revision"], c.options["connection_id"], c.options["request_id"]); err != nil {
				return errors.New("hardware-driver requires --driver-action and --wiring-revision from hardware, --connection-id and --request-id")
			}
		} else if c.has("driver_action") {
			return errors.New("--driver-action requires hardware-driver")
		} else if c.has("wiring_revision") || c.has("connection_id") {
			if !strings.HasPrefix(c.options["kind"], "hardware-") || c.options["kind"] == "hardware-flash" {
				return errors.New("--connection-id and --wiring-revision require a board control action")
			}
			if c.has("wiring_revision") && c.options["wiring_revision"] == "" || c.has("connection_id") && c.options["connection_id"] == "" {
				return errors.New("hardware revision and connection cannot be empty when supplied")
			}
		}
	}
	if c.has("login_os") && (c.has("init_boot_marker") || c.action == "task-start" && c.options["kind"] != "identify") {
		return errors.New("--login-os requires identify without --init-boot-marker")
	}
	if c.action == "boot-log" && c.has("latest") == c.has("id") {
		return errors.New("use exactly one of --latest or --id")
	}
	if c.action == "task" && c.has("commands_limit") && (c.integer("commands_limit") < 1 || c.integer("commands_limit") > 100) {
		return errors.New("--commands-limit must be between 1 and 100")
	}
	return nil
}
