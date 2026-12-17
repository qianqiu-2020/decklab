//go:build decklab_registry_slice

package stationcore

import (
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationartifact"
)

func (r request) artifactOwner() (stationartifact.Owner, error) {
	o := stationartifact.Owner{Actor: r.actor}
	if r.connection != "" {
		return o, problem(403, "artifacts require board access")
	}
	if r.data == nil {
		o.Serial = optional(r.q.Get("serial"))
	} else if value, ok := r.data["serial"]; ok && value != nil {
		serial, ok := value.(string)
		if !ok {
			return o, problem(400, "invalid artifact owner")
		}
		o.Serial = &serial
	}
	return o, nil
}
func (s *Station) handleArtifact(r request) (int, object, error) {
	o, e := r.artifactOwner()
	if e != nil {
		return 0, nil, e
	}
	m := r.data
	var row *stationartifact.Record
	switch r.path {
	case "artifact":
		row, e = s.artifacts.Get(r.ctx, r.q.Get("id"), o)
	case "artifact-create":
		var serial string
		if text(m, "target_id") != "" {
			if text(m, "task_id") != "" {
				return s.stageForSelection(r, o)
			}
			target, err := s.submittedFlash(r)
			if err != nil {
				return 0, nil, err
			}
			serial = serialOf(target)
		} else {
			if m["target_generation"] != nil || m["task_id"] != nil {
				return 400, nil, problem(400, "USB attachment required")
			}
			v, e := r.target(s)
			if e != nil {
				return 0, nil, e
			}
			serial = v.serial()
		}
		o.Serial = &serial
		size, e := intField(m, "size", -1, 0, math.MaxInt64)
		if e != nil || size < 0 {
			return 0, nil, problem(413, "invalid artifact direction or size")
		}
		created, err := s.artifacts.Create(r.ctx, o, "upload", text(m, "name"), size, nil)
		if err != nil {
			return 0, nil, err
		}
		row = created
	default:
		id := text(m, "id")
		original, err := s.artifacts.Get(r.ctx, id, o)
		if err != nil {
			return 0, nil, err
		}
		if original.Direction != "upload" && r.path != "artifact-delete" {
			return 0, nil, problem(409, "artifact is managed by a download task")
		}
		switch r.path {
		case "artifact-append":
			encoded := text(m, "data_b64")
			content, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil || strings.ContainsAny(encoded, "\r\n") {
				return 0, nil, problem(400, "invalid artifact base64")
			}
			offset, err := intField(m, "offset", -1, 0, math.MaxInt64)
			if err != nil {
				return 0, nil, err
			}
			row, e = s.artifacts.Append(r.ctx, id, o, "", offset, content)
		case "artifact-seal":
			row, e = s.artifacts.Seal(r.ctx, id, o, "", "")
		case "artifact-delete":
			row, e = s.artifacts.Remove(r.ctx, id, o)
		}
	}
	if e != nil {
		return 0, nil, e
	}
	result := object{"artifact": row}
	if r.path == "artifact-delete" && row.Direction == "upload" && row.State == "deleted" && row.SHA256 != "" && imageExtension.MatchString(row.Name) {
		result["image_cache"] = s.removeDeletedImage(r.ctx, row.SHA256)
	}
	if r.path == "artifact-seal" && m["prepare_image"] == true {
		s.prepareAfterUpload(r, row, result)
	}
	if r.path == "artifact-create" && text(m, "target_id") != "" {
		result["ok"] = true
	}
	return 200, result, nil
}

var artifactRange = regexp.MustCompile("^bytes=([0-9]{1,18})-([0-9]{1,18})$")

func (s *Station) downloadArtifact(w http.ResponseWriter, raw *http.Request, r request) error {
	o, e := r.artifactOwner()
	if e != nil {
		return e
	}
	row, src, e := s.artifacts.Read(r.ctx, r.q.Get("id"), o, "")
	if e != nil {
		return e
	}
	defer src.Close()
	if row.Direction != "download" || row.State != "available" {
		return problem(409, "download artifact is unavailable")
	}
	code, offset, n := 200, int64(0), row.Size
	if v := raw.Header.Values("Range"); len(v) > 0 {
		bounds := artifactRange.FindStringSubmatch(v[0])
		if len(v) != 1 || bounds == nil {
			return problem(416, "invalid artifact byte range")
		}
		offset, _ = strconv.ParseInt(bounds[1], 10, 64)
		last, _ := strconv.ParseInt(bounds[2], 10, 64)
		last = min(last, row.Size-1)
		if last < offset {
			return problem(416, "artifact byte range is outside the file")
		}
		code, n = 206, last-offset+1
		if _, e = src.Seek(offset, io.SeekStart); e != nil {
			return problem(503, "artifact is unavailable")
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, last, row.Size))
	} else {
		w.Header().Set("X-Checksum-SHA256", row.SHA256)
	}
	fallback := strings.Map(func(c rune) rune {
		if c < 32 || c >= 127 || c == '"' || c == '\\' {
			return '_'
		}
		return c
	}, row.Name)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", fallback, strings.ReplaceAll(url.QueryEscape(row.Name), "+", "%20")))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	w.WriteHeader(code)
	buf := make([]byte, 65536)
	for n > 0 {
		if r.ctx.Err() != nil || s.ctx.Err() != nil || s.grants.CheckActor(r.ctx, r.actor, r.generation) != nil {
			return nil
		}
		k, e := src.Read(buf[:min(n, int64(len(buf)))])
		if k > 0 {
			if _, err := w.Write(buf[:k]); err != nil {
				return nil
			}
			n -= int64(k)
		}
		if e != nil || k == 0 {
			return nil
		}
	}
	return nil
}

// A task awaiting selection may already have moved to a prepared loader.
// Its worker owns both generations and serializes uploads with confirmation.
func (s *Station) stageForSelection(r request, o stationartifact.Owner) (int, object, error) {
	id := text(r.data, "task_id")
	if !taskID.MatchString(id) {
		return 400, nil, problem(400, "invalid flash task")
	}
	if _, err := s.readJob(r, id); err != nil {
		return 0, nil, err
	}
	s.jobs.mu.Lock()
	j := s.jobs.active[id]
	s.jobs.mu.Unlock()
	if j == nil || j.stageUpload == nil || j.r.actor != o.Actor {
		return 409, nil, problem(409, "flash selection is no longer available")
	}
	return j.stageUpload(r)
}
