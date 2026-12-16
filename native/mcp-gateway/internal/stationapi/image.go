package stationapi

import (
	"context"
	"errors"
	"maps"
	"net/url"
)

func (s *Session) imageTool(ctx context.Context, name string, args Object) (Object, error) {
	data := Object{}
	if name == "list_images" || name == "list_downloaded_images" {
		if selector := str(args, "device"); selector != "" {
			a, e := s.Select(ctx, selector)
			if e != nil {
				return nil, e
			}
			if a.Serial != "" {
				data["serial"] = a.Serial
			}
		}
		if name == "list_images" {
			data["source"], data["path"], data["refresh"] = textOr(args, "source", "public"), str(args, "path"), "0"
			if args["refresh"] == true {
				data["refresh"] = "1"
			}
			return s.Get(ctx, Attachment{}, "/api/image-catalog", data)
		}
		if args["history"] == true {
			data["history"] = "1"
		}
		return s.Get(ctx, Attachment{}, "/api/image-library", data)
	}
	id := str(args, "request_id")
	if !requestID.MatchString(id) {
		return nil, errors.New(invalidRequest)
	}
	data["url"], data["request_id"] = args["url"], id
	for _, k := range []string{"name", "sha256", "task_id"} {
		if v := str(args, k); v != "" {
			data[k] = v
		}
	}
	host := name == "download_controller_image"
	var scope flashScope
	var e error
	if host {
		if s.actor != "web" {
			return nil, errOwner
		}
	} else {
		scope, e = s.flashScope(ctx, obj(args, "target"), true, true)
		if e != nil {
			return nil, e
		}
		maps.Copy(data, scope.fields())
	}
	check := func(reply Object) bool {
		t := obj(reply, "task")
		if t["kind"] != "image-download" || !receiptID.MatchString(str(t, "id")) {
			return false
		}
		targets := list(t, "targets")
		if len(targets) != 1 {
			return false
		}
		a, _ := targets[0].(Object)
		if a["connection_id"] != "image-downloads" || host && a["serial"] != "" || scope.Serial != "" && a["serial"] != scope.Serial {
			return false
		}
		// A cache hit has its own request ID, but the task retains the ID that
		// started it. The collector verifies the digest when binding either ID.
		return reply["request_id"] == id || !host && t["request_id"] == id
	}
	readOnly := host && args["lookup_only"] == true
	if !readOnly {
		key := "image-download:" + id
		if !host {
			key = scope.ID
			if key == "" {
				key = scope.Serial
			}
		}
		unlock, e := s.server.writes.try(s.operationKey(key))
		if e != nil {
			return nil, e
		}
		defer unlock()
		reply, _, f := s.command(ctx, "/api/image-download", data)
		if f == nil && check(reply) {
			return reply, nil
		}
		if f != nil && (f.Rejected || !f.Attempted) {
			return nil, f
		}
	}
	var reply Object
	var f *Failure
	if host {
		data["lookup_only"] = true
		reply, _, f = s.command(ctx, "/api/image-download", data)
	} else {
		// Downloads belong to a board, not to a particular USB generation.
		query := url.Values{"request_id": {id}}
		if sn := str(data, "serial"); sn != "" {
			query.Set("serial", sn)
		}
		reply, f = s.read(ctx, "/api/task", query)
	}
	if f == nil && check(reply) {
		return reply, nil
	}
	if readOnly && f != nil {
		return nil, f
	}
	if f == nil {
		return nil, unconfirmed(id, "", errReceipt)
	}
	return nil, unconfirmed(id, "", f)
}
