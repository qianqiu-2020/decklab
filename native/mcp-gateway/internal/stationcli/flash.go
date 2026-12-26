package stationcli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationflash"
)

// The USB path goes through the same admission, lease and original-receipt
// checks as MCP. A stale USB generation must never fall back to --device.
func (c *invocation) usbCommand() bool {
	switch c.action {
	case "flash-targets", "flash-probe", "flash-identify", "flash-disks", "flash-download":
		return true
	case "flash-capabilities", "flash-upload", "flash-start", "flash-plan", "flash-events":
		return c.has("target_id") || c.has("target_generation") || c.has("serial") || c.has("media_id") || stationflash.CardMode(c.options["mode"]) ||
			c.action == "flash-plan" && (c.has("binding_revision") || c.has("request_id") || c.has("firmware_artifact") || c.has("firmware_table"))
	}
	return false
}

func (c *invocation) directFlash(ctx context.Context, api *stationapi.Session) (fields, error) {
	o := c.options
	if o["device"] != "" {
		return nil, errors.New("use a single USB target without --device")
	}
	if c.action == "flash-targets" {
		return api.Flash(ctx, "list_flash_targets", fields{})
	}
	t := o.values("target_id", "target_generation", "serial")
	if o["target_id"] == "" || o["target_generation"] == "" {
		return nil, errors.New("choose --target-id and --target-generation from flash-targets")
	}
	if (c.action == "flash-upload" || c.action == "flash-plan" || c.action == "flash-start" || c.action == "flash-disks" || c.action == "flash-download") && strings.TrimSpace(o["serial"]) == "" {
		return nil, errors.New("read the board serial with flash-identify and provide --serial")
	}
	args := o.values("request_id", "plan_id")
	args["target"] = t
	if c.has("binding_revision") {
		args["binding_revision"] = json.Number(o["binding_revision"])
	}
	switch c.action {
	case "flash-probe":
		return api.Flash(ctx, "probe_flash_target", args)
	case "flash-capabilities":
		return api.Flash(ctx, "flash_capabilities", args)
	case "flash-events":
		args["task_id"] = o["id"]
		args["after"] = json.Number(o["after"])
		return api.Flash(ctx, "get_flash_events", args)
	case "flash-identify":
		return api.Flash(ctx, "read_board_eeprom", args)
	case "flash-disks":
		args["removable"] = o.has("removable")
		return api.Flash(ctx, "inspect_flash_disks", args)
	case "flash-download":
		args["url"] = o["image_url"]
		if c.has("sha256") {
			args["sha256"] = o["sha256"]
		}
		return api.Flash(ctx, "download_image", args)
	case "flash-upload":
		row, e := api.StageUSB(ctx, t, o["local"])
		if e != nil {
			return nil, e
		}
		return fields{"ok": true, "artifact": row}, nil
	case "flash-plan":
		if o["binding_revision"] == "" || o["request_id"] == "" {
			return nil, errors.New("provide --binding-revision and --request-id for this USB preview")
		}
		args["artifact_id"], args["mode"], args["verify"] = o["artifact"], o["mode"], o["verify"]
		if c.has("target_storage") {
			args["target_storage"] = o["target_storage"]
		}
		if c.has("media_id") {
			args["media_id"] = o["media_id"]
		}
		if c.has("firmware_artifact") {
			args["firmware_artifact_id"] = o["firmware_artifact"]
		}
		if c.has("firmware_table") {
			args["firmware_table"] = o["firmware_table"]
		}
		if len(c.partitions) > 0 {
			if o["mode"] != "partitions" {
				return nil, errors.New("--partition requires --mode partitions")
			}
			if o["artifact"] == "" {
				args["artifact_id"] = c.partitions[0]["artifact_id"]
			}
			var selections []any
			for _, p := range c.partitions {
				selections = append(selections, p)
			}
			args["selections"] = selections
		}
		return api.Flash(ctx, "preview_flash", args)
	case "flash-start":
		return api.Flash(ctx, "start_flash", args)
	}
	return nil, errors.New("unsupported USB command")
}
