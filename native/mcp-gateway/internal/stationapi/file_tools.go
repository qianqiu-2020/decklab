package stationapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// MCP staging is limited to caller-owned bytes. It must never open a local
// file named in tool input. Direct CLI transfers use Stage and Fetch.
var fileTools = map[string]action{
	"create_file_artifact":    (*Session).createArtifact,
	"prepare_direct_upload":   (*Session).prepareDirectUpload,
	"prepare_direct_download": (*Session).prepareDirectDownload,
	"append_artifact":         artifactMutation("append"),
	"seal_artifact":           artifactMutation("seal"),
	"delete_artifact":         artifactMutation("delete"),
	"get_artifact":            (*Session).artifactInfo,
	"read_download_artifact":  (*Session).readBytes,
	"upload_file":             fileAction("file-upload"),
	"download_file":           fileAction("file-download"),
	"copy_file":               fileAction("file-copy"),
}

func checkFileAttachment(a Attachment, args Object) error {
	if str(args, "connection_id") == "" {
		return failure("connection-required", "Use the selected connection_id from list_devices")
	}
	return a.Current(args)
}

func (s *Session) createArtifact(ctx context.Context, a Attachment, args Object) (Object, error) {
	if e := checkFileAttachment(a, args); e != nil {
		return nil, e
	}
	result, err := s.Post(ctx, a, "/api/artifact-create", Object{"name": args["name"], "size": args["size"]})
	if err == nil {
		result["direct_upload"] = uploadInstructions()
	}
	return result, err
}

func uploadInstructions() Object {
	return Object{
		"method": "POST", "append_path": "/api/artifact-append", "append_fields": []string{"id", "offset", "data_b64"},
		"chunk_bytes": 1 << 20, "seal_path": "/api/artifact-seal", "seal_fields": []string{"id"},
		"authorization": "Use the verified station HTTPS origin and the same Bearer as /mcp. If a proxy holds it, use prepare_direct_upload with a local secret digest when available. If you cannot reach the station or the tool is unavailable, use append_artifact and seal_artifact via MCP.",
	}
}

func (s *Session) transferTicket(ctx context.Context, path string, args Object) (Object, error) {
	id, digest := str(args, "artifact_id"), str(args, "token_sha256")
	if !receiptID.MatchString(id) || !revisionHash.MatchString(digest) || len(args) != 2 {
		return nil, errors.New("Use an artifact ID and SHA-256 of a fresh local secret in lowercase hex")
	}
	reply, err := s.Post(ctx, Attachment{}, path, Object{"id": id, "token_sha256": digest})
	if err != nil {
		return nil, err
	}
	if reply["artifact_id"] != id || str(reply, "token_prefix") == "" {
		return nil, errors.New("Direct transfer ticket was not confirmed")
	}
	return reply, nil
}

func (s *Session) prepareDirectUpload(ctx context.Context, _ Attachment, args Object) (Object, error) {
	reply, err := s.transferTicket(ctx, "/api/artifact-upload-token", args)
	if err != nil {
		return nil, err
	}
	direct := uploadInstructions()
	direct["authorization"] = "Use Authorization: Bearer <token_prefix><local secret> only at the verified station HTTPS origin. Never send the secret to MCP. After a lost reply, check get_artifact before continuing."
	reply["direct_upload"] = direct
	return reply, nil
}

func (s *Session) prepareDirectDownload(ctx context.Context, _ Attachment, args Object) (Object, error) {
	reply, err := s.transferTicket(ctx, "/api/artifact-download-token", args)
	if err != nil {
		return nil, err
	}
	size, valid := number64(reply, "size")
	if !valid || size < 0 || !revisionHash.MatchString(str(reply, "sha256")) ||
		reply["download_path"] != "/api/artifact-download?id="+str(args, "artifact_id") {
		return nil, errors.New("Direct download ticket was not confirmed")
	}
	out := fields(reply, []string{"ok", "artifact_id", "size", "sha256", "token_prefix", "expires_at", "download_path"})
	out["authorization"] = "GET download_path on the verified station HTTPS origin with Authorization: Bearer <token_prefix><local secret>. Do not follow redirects or expose the secret to MCP. Verify size and SHA-256 locally."
	return out, nil
}

func artifactMutation(method string) action {
	return func(s *Session, ctx context.Context, a Attachment, args Object) (Object, error) {
		id := str(args, "artifact_id")
		if !receiptID.MatchString(id) {
			return nil, errors.New("Invalid artifact ID")
		}
		data := Object{"id": id}
		if method == "append" {
			v, ok := args["data_b64"].(string)
			if !ok || len(v) > 60000 {
				return nil, errors.New("Use at most 60000 base64 characters per artifact chunk")
			}
			data["data_b64"], data["offset"] = v, args["offset"]
		}
		current, e := s.authorized(a, args, false)
		if e != nil {
			return nil, e
		}
		return current.Post(ctx, Attachment{}, "/api/artifact-"+method, data)
	}
}
func (s *Session) artifactInfo(ctx context.Context, a Attachment, args Object) (Object, error) {
	id := str(args, "artifact_id")
	if !receiptID.MatchString(id) {
		return nil, errors.New("Invalid artifact ID")
	}
	data, e := s.Get(ctx, a, "/api/artifact", Object{"id": id})
	if e != nil {
		return nil, e
	}
	m := obj(data, "artifact")
	if m["id"] != id {
		return nil, errors.New("Artifact identity changed")
	}
	if m["direction"] == "download" && m["state"] == "available" {
		relative := "/api/artifact-download?id=" + url.QueryEscape(id)
		data["download_path"], data["download_url"] = relative, relative
		if s.server.cli {
			data["download_url"] = s.server.origin + relative
		}
	}
	return data, nil
}

func (s *Session) readBytes(ctx context.Context, a Attachment, args Object) (Object, error) {
	offset, e := integer(args, "offset", 0, 0, 999999999999999999)
	if e != nil {
		return nil, e
	}
	limit, e := integer(args, "limit", 32768, 1, 65536)
	if e != nil {
		return nil, e
	}
	info, e := s.artifactInfo(ctx, a, args)
	if e != nil {
		return nil, e
	}
	path := str(info, "download_path")
	m := obj(info, "artifact")
	size, e := integer(m, "size", -1, 0, 999999999999999999)
	if e != nil || path == "" || size < 0 || !revisionHash.MatchString(str(m, "sha256")) {
		return nil, errors.New("Download artifact is unavailable")
	}
	if offset > size {
		return nil, errors.New("Byte offset is outside the artifact")
	}
	n := min(limit, size-offset)
	end := offset + n
	var data []byte
	if n != 0 {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, s.server.origin+path, nil)
		if e != nil {
			return nil, errors.New("Invalid download URL")
		}
		req.Header.Set("Authorization", s.authorization)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, end-1))
		req.Header.Set("Accept-Encoding", "identity")
		reply, e := s.server.client.Do(req)
		if e != nil {
			return nil, errors.New("Artifact range request failed")
		}
		defer reply.Body.Close()
		if reply.StatusCode != 206 || reply.Header.Get("Content-Length") != strconv.Itoa(n) || reply.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, end-1, size) {
			return nil, errors.New("Download range does not match artifact metadata")
		}
		data, e = io.ReadAll(io.LimitReader(reply.Body, int64(n)+1))
		if e != nil || len(data) != n {
			return nil, errors.New("Artifact range response was incomplete")
		}
	}
	return Object{"artifact_id": m["id"], "offset": offset, "next_offset": end, "size": size, "sha256": m["sha256"], "data_b64": base64.StdEncoding.EncodeToString(data), "more": end < size}, nil
}

func fileAction(kind string) action {
	return func(s *Session, ctx context.Context, a Attachment, args Object) (Object, error) {
		if e := checkFileAttachment(a, args); e != nil {
			return nil, e
		}
		fields := Object{"path": args["path"], "channel": textOr(args, "channel", "serial")}
		var dst Attachment
		if kind == "file-upload" {
			fields["artifact_id"], fields["overwrite"] = args["artifact_id"], args["overwrite"] == true
		}
		if kind == "file-copy" {
			if strings.TrimSpace(str(args, "to_device")) == "" {
				return nil, errors.New("Choose a destination device")
			}
			var e error
			dst, e = s.Select(ctx, str(args, "to_device"))
			if e != nil {
				return nil, e
			}
			if dst.Key == a.Key || dst.Connection == a.Connection {
				return nil, errors.New("Source and destination must be different devices")
			}
			if e = checkFileAttachment(dst, Object{"connection_id": args["to_connection_id"]}); e != nil {
				return nil, e
			}
			delete(fields, "channel")
			fields["to_key"], fields["to_serial"], fields["to_connection_id"] = dst.Key, dst.Serial, dst.Connection
			fields["to_path"], fields["overwrite"] = args["to_path"], args["overwrite"] == true
			fields["source_channel"], fields["destination_channel"] = textOr(args, "source_channel", "serial"), textOr(args, "destination_channel", "serial")
		}
		if e := s.transferContract(ctx, fields, true); e != nil {
			return nil, e
		}
		writer, done, e := s.Write(a, args)
		if e != nil {
			return nil, e
		}
		defer done()
		if kind == "file-copy" {
			_, release, e := s.Write(dst, Object{"connection_id": dst.Connection})
			if e != nil {
				return nil, e
			}
			defer release()
		}
		return writer.Submit(ctx, a, kind, str(args, "request_id"), fields)
	}
}
