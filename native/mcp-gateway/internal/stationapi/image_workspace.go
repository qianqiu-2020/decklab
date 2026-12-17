package stationapi

import (
	"context"
	"errors"
)

func (s *Session) imageWorkspace(ctx context.Context, name string, args Object) (Object, error) {
	id, revision, path, rid := str(args, "artifact_id"), str(args, "revision"), str(args, "path"), str(args, "request_id")
	var data Object
	if (name == "import_controller_image" || name == "list_controller_image_sources") && s.actor != "web" {
		return nil, errOwner
	}
	if (name == "read_image_workspace_text" || name == "edit_image_workspace") && revision == "" {
		return nil, errors.New("Supply the workspace revision from list_image_workspace")
	}
	switch name {
	case "list_controller_image_sources":
		data = Object{"action": "directories", "directory": str(args, "directory")}
	case "import_controller_image":
		action := "import"
		if args["archive_only"] == true {
			action = "import-archive"
		}
		return s.submitImage(ctx, "image-import", "", rid, Object{"action": action, "path": path})
	case "list_image_workspace":
		data = Object{"action": "list", "id": id}
	case "read_image_workspace_text":
		data = Object{"action": "read", "id": id, "revision": revision, "path": path}
	case "stage_image_workspace_file":
		data = Object{"action": "stage", "name": str(args, "name"), "size": args["size"]}
		if id != "" {
			data["id"] = id
		}
	case "edit_image_workspace":
		action, binary := str(args, "action"), str(args, "replacement_id")
		data = Object{"action": action, "revision": revision}
		text, ok := args["text"].(string)
		switch {
		case action == "save" && path != "" && ok && binary == "":
			data["path"], data["text"] = path, text
		case action == "replace" && path != "" && receiptID.MatchString(binary) && args["text"] == nil:
			data["path"], data["replacement_id"] = path, binary
		case action == "fork" && binary == "" && path == "" && args["text"] == nil:
		default:
			return nil, errors.New("Save requires a path and text, replace requires a path and sealed artifact, and fork takes no file arguments")
		}
		return s.submitImage(ctx, "image-workspace", id, rid, data)
	case "select_image_partition_table":
		data = Object{"action": "select-table", "path": args["destination"], "table_id": args["source_artifact_id"], "table": args["table"]}
		if revision != "" {
			data["revision"] = revision
		}
		return s.submitImage(ctx, "image-workspace", id, rid, data)
	default:
		return nil, errors.New("Unknown workspace action")
	}
	return s.Post(ctx, Attachment{}, "/api/image-workspace", data)
}
