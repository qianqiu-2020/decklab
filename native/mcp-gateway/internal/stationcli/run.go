package stationcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationapi"
)

var shellID = regexp.MustCompile(`^(adb|ssh)[a-f0-9]+$`)

// Platform-specific, long-lived clients publish one ready event on stdout.
// They keep diagnostics on stderr, separate from the device data stream.
var streams = map[string]func(context.Context, options, *stationapi.Session, stationapi.Attachment, io.Writer) error{}

func diagnostic(err error) fields {
	r := fields{"ok": false, "error": err.Error()}
	var f *stationapi.Failure
	if errors.As(err, &f) {
		if f.Status > 0 {
			r["status"] = f.Status
		}
		if v, ok := f.Detail["code"].(string); ok && v != "" {
			r["code"] = v
		}
		if r["code"] == "submission-unconfirmed" || r["code"] == "channel-unconfirmed" {
			for _, k := range []string{"request_id", "task_id", "outcome"} {
				if v, ok := f.Detail[k].(string); ok {
					r[k] = v
				}
			}
		}
	}
	return r
}

func Run(ctx context.Context, args []string, stdin io.Reader, output, stderr io.Writer) int {
	var c invocation
	if err := c.parse(args); err != nil {
		fmt.Fprintln(stderr, "decklabctl:", err)
		return 2
	}
	if c.help {
		c.usage(output)
		return 0
	}
	if serve := streams[c.action]; serve != nil {
		api, err := c.connect()
		var a stationapi.Attachment
		if err == nil {
			if c.options["device"] == "" {
				err = errors.New("--device is required")
			} else {
				a, err = api.Select(ctx, c.options["device"])
			}
		}
		if err == nil {
			err = serve(ctx, c.options, api, a, output)
		}
		if err != nil && ctx.Err() == nil {
			_ = json.NewEncoder(stderr).Encode(diagnostic(err))
			return 1
		}
		return 0
	}
	result, err := c.run(ctx, stdin)
	if err != nil {
		result = diagnostic(err)
	}
	enc := json.NewEncoder(output)
	enc.SetEscapeHTML(false)
	if enc.Encode(result) != nil || result["ok"] == false {
		return 1
	}
	return 0
}

func (c *invocation) connect() (*stationapi.Session, error) {
	o := c.options
	return stationapi.Connect(o["url"], o["token"], o["actor"], o.timeout("http_timeout"))
}

func (c *invocation) run(ctx context.Context, stdin io.Reader) (fields, error) {
	o := c.options
	api, err := c.connect()
	if err != nil {
		return nil, err
	}
	if name, ok := channelCommands[c.action]; ok {
		return c.channel(ctx, api, name)
	}
	if c.usbCommand() {
		return c.directFlash(ctx, api)
	}
	var a, b stationapi.Attachment
	switch c.action {
	case "health", "capabilities", "devices", "diagnostics":
		return api.Get(ctx, a, "/api/"+c.action, nil)
	case "tasks", "task", "task-request", "task-cancel", "file-fetch", "flash-events":
	default:
		if o["device"] == "" {
			return nil, errors.New("--device is required; run devices to find the full key")
		}
	}
	if o["device"] != "" {
		a, err = api.Select(ctx, o["device"])
		if err != nil {
			return nil, err
		}
	}
	if c.action == "file-copy" || c.action == "boot-compare" && o["baseline_device"] != "" {
		other := o["baseline_device"]
		if c.action == "file-copy" {
			other = o["to_device"]
		}
		b, err = api.Select(ctx, other)
		if err != nil {
			return nil, err
		}
	}
	result, err := c.perform(ctx, api, a, b, stdin)
	if err != nil {
		return nil, err
	}
	if a.Alias != nil && b.Alias != nil {
		if _, ok := result["resolved_devices"]; !ok {
			result["resolved_devices"] = []fields{a.Alias, b.Alias}
		}
	} else {
		a.WithSelection(result)
		b.WithSelection(result)
	}
	return result, nil
}

func (c *invocation) perform(ctx context.Context, api *stationapi.Session, a, b stationapi.Attachment, stdin io.Reader) (fields, error) {
	o := c.options
	get := func(route string, query fields) (fields, error) { return api.Get(ctx, a, "/api/"+route, query) }
	post := func(route string, p fields) (fields, error) { return api.Post(ctx, a, "/api/"+route, p) }
	submit := func(kind string, params fields) (fields, error) {
		request := o["request_id"]
		if !o.has("request_id") {
			request = stationapi.RandomID(16)
		}
		return api.Submit(ctx, a, kind, request, params)
	}
	switch c.action {
	case "tasks":
		q := o.values("limit", "offset")
		if a.Serial != "" {
			q["target_serial"] = a.Serial
		}
		return get("tasks", q)
	case "task":
		if o.has("commands_after") || o.has("commands_limit") {
			args := fields{"task_id": o["id"]}
			for _, k := range []string{"commands_after", "commands_limit"} {
				if o.has(k) {
					args[k] = json.Number(o[k])
				}
			}
			return api.GetTask(ctx, a, args)
		}
		return get("task", o.values("id"))
	case "task-request":
		return api.Original(ctx, a, o["request_id"])
	case "task-cancel", "operation-cancel", "input-release":
		return post(c.action, o.values("id"))
	case "task-start":
		if o["kind"] == "hardware-driver" || o.has("connection_id") || o.has("wiring_revision") {
			args := o.values("kind", "driver_action", "wiring_revision", "connection_id", "request_id")
			if !o.has("request_id") {
				args["request_id"] = stationapi.RandomID(16)
			}
			return api.Action(ctx, a, "start_task", args)
		}
		if o.has("new_session") {
			return submit(o["kind"], fields{"new_session": true})
		}
		return submit(o["kind"], o.values("login_os"))
	case "adb-command":
		return submit("adb-command", fields{"command": o["command"], "timeout": o.integer("timeout")})
	case "flash-upload", "flash-plan", "flash-start", "flash-selection", "flash-continue", "flash-recovery":
		return c.flash(ctx, api, a)
	case "flash-events":
		return get("flash-events", o.values("id", "after"))
	case "read":
		return api.ReadTail(ctx, a, o["sid"], o.integer("off"), o.integer("tail"))
	case "rename":
		return post("label", o.values("label"))
	case "input-claim":
		return post("input-claim", nil)
	case "input-owner":
		return api.InputOwner(ctx, a, o.values("channel", "session_name"))
	case "boot-log":
		id := o["id"]
		if o.has("latest") {
			history, err := get("logs", nil)
			if err != nil {
				return nil, err
			}
			boots, _ := history["boots"].([]any)
			if len(boots) != 0 {
				latest, _ := boots[0].(fields)
				id, _ = latest["id"].(string)
			}
			if id == "" {
				return nil, errors.New("No detected boot is archived; collection may have started after boot")
			}
		}
		return get("boot-log", fields{"id": id})
	case "boot-search":
		return get("boot-search", fields{"q": o["query"], "offset": o["offset"]})
	case "log":
		return get("log", o.values("file", "off"))
	case "send":
		text := o["text"]
		if o.has("file") {
			if o["file"] != "-" {
				f, err := os.Open(o["file"])
				if err != nil {
					return nil, err
				}
				defer f.Close()
				stdin = f
			}
			raw, err := io.ReadAll(io.LimitReader(stdin, 65537))
			if err != nil {
				return nil, err
			}
			if len(raw) > 65536 || !utf8.Valid(raw) {
				return nil, errors.New("Expected bounded UTF-8 terminal input")
			}
			text = strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n")
		}
		if o.has("enter") {
			text += "\r"
		}
		return post("session-send", fields{"sid": o["sid"], "data": text})
	case "file-fetch":
		return api.Fetch(ctx, a, o["id"], o["local"], o.has("overwrite"))
	case "file-put", "file-get", "file-copy":
		return c.transfer(ctx, api, a, b)
	case "boot-compare":
		if b.Key == "" {
			b = a
		}
		return api.Get(ctx, stationapi.Attachment{}, "/api/boot-compare", fields{"left_key": b.Key, "left_serial": b.Serial, "left_id": o["baseline_id"], "right_key": a.Key, "right_serial": a.Serial, "right_id": o["target_id"]})
	case "exec":
		return api.Execute(ctx, a, o["command"], o.timeout("timeout"), o.values("ssh_user", "ssh_password"))
	case "adb-open":
		reply, err := submit("adb-connect", nil)
		if err != nil {
			return nil, err
		}
		return api.WaitComplete(ctx, a, reply)
	case "adb-close", "ssh-close":
		if !shellID.MatchString(o["sid"]) || !strings.HasPrefix(o["sid"], c.action[:3]) {
			return nil, fmt.Errorf("--sid must identify a %s session", c.action[:3])
		}
		return post("session-close", o.values("sid"))
	case "identify":
		if o.has("login_os") {
			reply, err := submit("identify", o.values("login_os"))
			if err != nil {
				return nil, err
			}
			return api.WaitComplete(ctx, a, reply)
		}
		p := fields{}
		if o.has("init_boot_marker") {
			p["init_boot_marker"] = true
		}
		return post("identify", p)
	case "ssh-open":
		return post("ssh-connect", o.values("ssh_user", "ssh_password"))
	case "flash-capabilities", "hardware", "operation", "sessions", "activity", "logs":
		return get(c.action, nil)
	}
	return nil, errors.New("unsupported command")
}

func (c *invocation) transfer(ctx context.Context, api *stationapi.Session, a, b stationapi.Attachment) (fields, error) {
	o := c.options
	background, overwrite := o.has("background"), o.has("overwrite")
	payload := o.values("channel", "source_channel", "destination_channel")
	if err := api.TransferOptions(ctx, payload); err != nil {
		return nil, err
	}
	payload["path"] = o["remote"]
	switch c.action {
	case "file-put":
		artifact, err := api.Stage(ctx, a, o["local"])
		if err != nil {
			return nil, err
		}
		payload["kind"], payload["artifact_id"], payload["overwrite"] = "file-upload", artifact["id"], overwrite
	case "file-get":
		if background {
			if o["local"] != "" {
				return nil, errors.New("--background saves on the host; omit --local and retrieve with file-fetch")
			}
		} else {
			if o["local"] == "" {
				return nil, errors.New("--local is required unless --background")
			}
			if _, err := stationapi.Destination(o["local"], overwrite); err != nil {
				return nil, err
			}
		}
		payload["kind"] = "file-download"
	case "file-copy":
		if a.Key == b.Key && a.Connection == b.Connection {
			return nil, errors.New("Source and destination must be different devices")
		}
		payload["kind"], payload["to_path"], payload["overwrite"] = "file-copy", o["to_path"], overwrite
		payload["to_key"], payload["to_serial"], payload["to_connection_id"] = b.Key, b.Serial, b.Connection
	}
	reply, err := api.Post(ctx, a, "/api/task-start", payload)
	if err != nil || background {
		return reply, err
	}
	result, err := api.WaitComplete(ctx, a, reply)
	if err != nil || c.action != "file-get" {
		return result, err
	}
	return api.Fetch(ctx, a, result["task_id"].(string), o["local"], overwrite)
}

func (c *invocation) flash(ctx context.Context, api *stationapi.Session, a stationapi.Attachment) (fields, error) {
	o := c.options
	path := "/api/flash-selection"
	p := o.values("id", "plan_id", "layout_digest", "request_id", "attempt_id", "reason")
	switch c.action {
	case "flash-upload":
		if a.Serial == "" {
			return nil, errors.New("Flashing requires a registered board serial")
		}
		artifact, err := api.Stage(ctx, a, o["local"])
		if err != nil {
			return nil, err
		}
		return fields{"ok": true, "artifact": artifact}, nil
	case "flash-plan":
		path = "/api/flash-plan"
		id := o["artifact"]
		if o["mode"] == "full" {
			if id == "" || len(c.partitions) != 0 {
				return nil, errors.New("Full image mode requires --artifact and does not accept --partition")
			}
			if o["target_storage"] != "" {
				p["target_storage"] = o["target_storage"]
			}
		} else {
			if o["target_storage"] != "" {
				return nil, errors.New("--target-storage selects a complete disk")
			}
			if id == "" {
				if len(c.partitions) == 0 {
					return nil, errors.New("Partition mode requires --artifact or at least one --partition")
				}
				id = c.partitions[0]["artifact_id"].(string)
			}
		}
		p["mode"], p["verify"], p["artifact_id"] = o["mode"], o["verify"], id
		p["selections"] = append([]fields{}, c.partitions...)
	case "flash-start":
		path = "/api/task-start"
		p["kind"], p["binding_revision"] = "flash", o.integer("binding_revision")
	case "flash-selection":
		p["preview"], p["selections"] = true, c.partitions
	case "flash-continue":
	case "flash-recovery":
		path = "/api/flash-recovery"
		p["confirm_stopped"] = o.has("confirm_stopped")
	}
	result, err := api.Post(ctx, a, path, p)
	var f *stationapi.Failure
	if o.has("request_id") && errors.As(err, &f) && f.Status == 0 && f.Attempted {
		return nil, fmt.Errorf("Flash request %s is unconfirmed: inspect the original task before any new submission: %w", o["request_id"], err)
	}
	return result, err
}
