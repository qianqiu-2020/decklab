package stationapi

import (
	"context"
	"errors"

	"decklab/mcp-gateway/internal/stationflash"
)

func (s *Session) selectFlash(ctx context.Context, v flashScope, args Object, preview bool) (Object, error) {
	id, layout := str(args, "task_id"), str(args, "layout_digest")
	if !receiptID.MatchString(id) || layout == "" {
		return nil, errors.New("Use the storage task and its original layout digest")
	}
	m := v.fields()
	m["id"], m["layout_digest"] = id, layout
	if preview {
		m["preview"], m["selections"] = true, args["selections"]
		if m["selections"] == nil {
			m["selections"] = []Object{}
		}
		for _, k := range []string{"skip_ec", "reset_after"} {
			if args[k] == true {
				m[k] = true
			}
		}
		mode, verify := str(args, "mode"), str(args, "verify")
		if mode == "" {
			mode = "partitions"
		}
		if verify == "" {
			verify = stationflash.DefaultVerification(mode, "if-supported")
		}
		if verify != "if-supported" {
			m["verify"] = verify
		}
		if image := str(args, "artifact_id"); image != "" {
			m["artifact_id"], m["mode"], m["verify"] = image, mode, verify
			for _, k := range []string{"firmware_artifact_id", "firmware_table", "target_storage"} {
				if str(args, k) != "" {
					m[k] = args[k]
				}
			}
			if source := str(args, "source_plan_id"); source != "" {
				m["plan_id"] = source
			}
		} else if mode != "partitions" || str(args, "firmware_artifact_id") != "" || str(args, "firmware_table") != "" {
			return nil, errors.New("Choose the workspace image artifact before adding firmware or changing write mode")
		}
	} else {
		if !requestID.MatchString(str(args, "request_id")) || !receiptID.MatchString(str(args, "plan_id")) {
			return nil, errors.New("Use the reviewed plan and a request ID")
		}
		m["request_id"], m["plan_id"] = args["request_id"], args["plan_id"]
		if args["retain_backup"] == true {
			m["retain_backup"] = true
		}
	}
	w, release, e := s.usbWrite(v, args)
	if e != nil {
		return nil, e
	}
	defer release()
	if preview {
		return w.Post(ctx, Attachment{}, "/api/flash-selection", m)
	}
	return w.updateUSB(ctx, v, m, id, "flash-confirmation-unconfirmed", func(t Object) bool {
		d := obj(obj(t, "flash"), "selection_request")
		return d["plan_id"] == m["plan_id"] && d["request_id"] == m["request_id"] && d["layout_digest"] == layout && (d["retain_backup"] == true) == (m["retain_backup"] == true)
	})
}
