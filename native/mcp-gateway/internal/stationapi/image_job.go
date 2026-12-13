package stationapi

import (
	"context"
	"errors"
	"net/url"
)

// A host image job does not control a board. Its attachment is the original
// artifact. Read the original request after a lost reply, including the exact
// operation for edits which may share the same source.
func (s *Session) submitImage(ctx context.Context, op, artifact, id string, data Object) (Object, error) {
	attachment := op
	if op != "image-import" {
		if !receiptID.MatchString(artifact) {
			return nil, errors.New("Select a sealed artifact")
		}
		data["id"] = artifact
		attachment += ":" + artifact
	}
	if !requestID.MatchString(id) {
		return nil, errors.New("Specify a stable image operation request ID")
	}
	caps, fail := s.read(ctx, "/api/capabilities", nil)
	if fail != nil {
		return nil, fail
	}
	if e := ValidateContract(caps, "image-prepare"); e != nil {
		return nil, e
	}
	flags := obj(caps, "features")
	exact := op == "image-workspace" && data["action"] != "select-table"
	archive := data["action"] == "import-archive"
	if op == "image-import" && (flags["durable_controller_image_import"] != true || archive && flags["controller_archive_import_mode"] != true) || exact && flags["image_workspace_edit_lookup"] != true {
		return nil, failure("unsupported-contract", "Station does not support exact image job lookup")
	}
	data["request_id"] = id
	unlock, e := s.server.writes.try(s.operationKey(attachment))
	if e != nil {
		return nil, e
	}
	defer unlock()
	same := func(reply Object) bool {
		r, e := readReceipt(reply, id)
		if e != nil || !receiptID.MatchString(r.id) || r.task["kind"] != "image-prepare" {
			return false
		}
		targets := list(r.task, "targets")
		if len(targets) != 1 {
			return false
		}
		target, _ := targets[0].(Object)
		return target["connection_id"] == attachment
	}
	path := "/api/" + op
	if op == "image-import" {
		path = "/api/image-workspace"
	}
	send := func() (Object, int, *Failure) {
		// The legacy edit digest uses exactly the browser body and excludes
		// adapter-injected scope fields for the owner.
		if exact {
			return s.exchange(ctx, path, nil, data)
		}
		return s.command(ctx, path, data)
	}
	doc, _, f := send()
	if f == nil && same(doc) {
		return doc, nil
	}
	if f != nil && (f.Rejected || !f.Attempted) {
		return nil, f
	}
	if op == "image-prepare" || op == "image-workspace" && flags["image_workspace_edit_lookup"] != true {
		doc, f = s.read(ctx, "/api/task", url.Values{"request_id": {id}})
	} else {
		if op == "image-import" {
			data["action"] = "import-status"
			if archive {
				data["archive_only"] = true
			}
		} else {
			data["lookup_only"] = true
		}
		doc, _, f = send()
	}
	if f == nil && same(doc) {
		return doc, nil
	}
	return nil, unconfirmed(id, "", errReceipt)
}
