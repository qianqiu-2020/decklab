package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func localPath(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[1:])
	}
	return filepath.Abs(path)
}

func (s *Session) Stage(ctx context.Context, a Attachment, path string) (Object, error) {
	return s.stage(ctx, a, nil, path)
}

// StageUSB pins creation to the selected live USB target. Later chunks are
// bound to the verified board and host artifact ID, not a serial connection.
func (s *Session) StageUSB(ctx context.Context, target Object, path string) (Object, error) {
	v, e := s.flashScope(ctx, target, true, false)
	if e != nil {
		return nil, e
	}
	if v.Serial == "" || v.expectedSerial != v.Serial {
		return nil, errors.New("use the verified --serial from flash-capabilities")
	}
	w, release, e := s.usbWrite(v, nil)
	if e != nil {
		return nil, e
	}
	defer release()
	return w.stage(ctx, Attachment{}, v.fields(), path)
}

func (s *Session) stage(ctx context.Context, a Attachment, usb Object, path string) (Object, error) {
	post := func(ctx context.Context, api string, data Object) (Object, error) {
		if usb != nil {
			data["serial"] = usb["serial"]
			if api == "/api/artifact-create" {
				data["target_id"], data["target_generation"] = usb["target_id"], usb["target_generation"]
			}
		}
		return s.Post(ctx, a, api, data)
	}
	name, err := localPath(path)
	if err != nil {
		return nil, err
	}
	if stat, err := os.Stat(name); err != nil || !stat.Mode().IsRegular() {
		return nil, errors.New("Local source must be a regular file")
	}
	source, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	stat, err := source.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return nil, errors.New("Local source must be a regular file")
	}
	reply, err := post(ctx, "/api/artifact-create", Object{"name": filepath.Base(name), "size": stat.Size()})
	if err != nil {
		return nil, err
	}
	id := str(obj(reply, "artifact"), "id")
	if !receiptID.MatchString(id) {
		return nil, errors.New("Invalid host artifact ID")
	}
	sealed := false
	defer func() {
		// Ownership may pass to a task only after a successful seal. In
		// particular never delete the artifact after a task-start error.
		if !sealed {
			post(context.WithoutCancel(ctx), "/api/artifact-delete", Object{"id": id})
		}
	}()
	hash := sha256.New()
	buf := make([]byte, 1<<20)
	var offset int64
	for {
		n, err := source.Read(buf)
		if n > 0 {
			if offset+int64(n) > stat.Size() {
				return nil, errors.New("Local source changed during staging")
			}
			reply, e := post(ctx, "/api/artifact-append", Object{"id": id, "offset": offset, "data_b64": base64.StdEncoding.EncodeToString(buf[:n])})
			if e != nil {
				return nil, e
			}
			hash.Write(buf[:n])
			offset += int64(n)
			if received, ok := number64(obj(reply, "artifact"), "received"); !ok || received != offset {
				return nil, errors.New("Host staging offset mismatch")
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if offset != stat.Size() {
		return nil, errors.New("Local source changed during staging")
	}
	reply, err = post(ctx, "/api/artifact-seal", Object{"id": id})
	if err != nil {
		return nil, err
	}
	artifact := obj(reply, "artifact")
	if size, ok := number64(artifact, "size"); !ok || size != offset || artifact["sha256"] != hex.EncodeToString(hash.Sum(nil)) || !optional(artifact, "id", id) {
		return nil, errors.New("Host staging SHA-256 mismatch")
	}
	artifact["id"] = id
	sealed = true
	return artifact, nil
}

func validChannel(c string) bool { return c == "serial" || c == "adb" || c == "ssh" }

func (s *Session) TransferOptions(ctx context.Context, options Object) error {
	return s.transferContract(ctx, options, false)
}
func (s *Session) transferContract(ctx context.Context, options Object, strict bool) error {
	var caps Object
	for _, name := range []string{"channel", "source_channel", "destination_channel"} {
		if !has(options, name) {
			continue
		}
		channel := str(options, name)
		if !validChannel(channel) {
			return errors.New("Choose a file transfer channel from serial, adb or ssh")
		}
		if channel == "serial" {
			continue
		}
		if caps == nil {
			c, f := s.read(ctx, "/api/capabilities", nil)
			if f != nil {
				return f
			}
			caps = c
			if strict {
				t := obj(caps, "file_transfer")
				pair := list(t, "copy_channel_parameters")
				if t["automatic_fallback"] != false || name == "channel" && t["channel_parameter"] != "channel" || name != "channel" && (len(pair) != 2 || pair[0] != "source_channel" || pair[1] != "destination_channel") {
					return failure("unsupported-contract", "Station does not advertise the selected file transfer channels")
				}
			}
		}
		if !slices.Contains(list(obj(caps, "file_transfer"), "channels"), any(channel)) {
			return errors.New("This station does not advertise the requested file transfer channel")
		}
	}
	return nil
}

func Destination(path string, overwrite bool) (string, error) {
	name, err := localPath(path)
	if err != nil {
		return "", err
	}
	if stat, err := os.Stat(filepath.Dir(name)); err != nil || !stat.IsDir() {
		return "", errors.New("Local destination directory does not exist")
	}
	if !overwrite {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return "", errors.New("Local destination already exists; pass --overwrite to replace it")
		}
	}
	return name, nil
}

// Fetch validates both the immutable task metadata and the complete body
// before atomically publishing a file next to the caller's destination.
func (s *Session) Fetch(ctx context.Context, a Attachment, id, path string, overwrite bool) (Object, error) {
	name, err := Destination(path, overwrite)
	if err != nil {
		return nil, err
	}
	reply, err := s.Get(ctx, a, "/api/task", Object{"id": id})
	if err != nil {
		return nil, err
	}
	task := obj(reply, "task")
	if task["id"] != id || task["kind"] != "file-download" || task["state"] != "completed" {
		return nil, errors.New("Task is not a completed file download")
	}
	result := obj(task, "result")
	size, ok := number64(result, "size")
	sha, artifact := str(result, "sha256"), str(result, "artifact_id")
	digest, err := hex.DecodeString(sha)
	if !ok || size < 0 || err != nil || len(digest) != sha256.Size || sha != strings.ToLower(sha) || !receiptID.MatchString(artifact) {
		return nil, errors.New("Invalid download task metadata")
	}
	q := url.Values{"id": {artifact}}
	if a.Key != "" {
		q.Set("key", a.Key)
	}
	if a.Serial != "" {
		q.Set("serial", a.Serial)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.server.origin+"/api/artifact-download?"+q.Encode(), nil)
	if err != nil {
		return nil, errors.New("Invalid download URL")
	}
	if s.authorization != "" {
		req.Header.Set("Authorization", s.authorization)
	}
	incoming, err := s.server.client.Do(req)
	if err != nil {
		return nil, errors.New("Task file transfer failed")
	}
	defer incoming.Body.Close()
	if incoming.StatusCode != 200 {
		return nil, &Failure{Status: incoming.StatusCode, Message: fmt.Sprintf("HTTP %d while retrieving task file", incoming.StatusCode)}
	}
	if incoming.Header.Get("Content-Length") != strconv.FormatInt(size, 10) || incoming.Header.Get("X-Checksum-SHA256") != sha {
		return nil, errors.New("Download headers do not match task metadata")
	}
	sink, err := os.CreateTemp(filepath.Dir(name), ".decklab-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(sink.Name())
	defer sink.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(sink, hash), incoming.Body)
	if err != nil || n != size || hex.EncodeToString(hash.Sum(nil)) != sha {
		return nil, errors.New("Downloaded file size or SHA-256 mismatch")
	}
	if err = sink.Sync(); err != nil {
		return nil, err
	}
	if err = sink.Close(); err != nil {
		return nil, err
	}
	if overwrite {
		err = os.Rename(sink.Name(), name)
	} else {
		err = os.Link(sink.Name(), name)
	}
	if err != nil {
		return nil, err
	}
	data := Object{"ok": true, "task_id": id, "local": name, "size": size, "sha256": sha}
	if validChannel(str(result, "channel")) {
		data["channel"] = result["channel"]
	}
	return data, nil
}

// WaitComplete is reserved for foreground CLI operations. An interrupt
// requests cancellation once, and never describes it as confirmed.
func (s *Session) WaitComplete(ctx context.Context, a Attachment, reply Object) (Object, error) {
	task := obj(reply, "task")
	id := str(task, "id")
	if id == "" {
		return nil, errors.New("Invalid task submission; inspect task history before retrying")
	}
	for {
		if task["id"] != id {
			return nil, errors.New("Task response belongs to a different operation")
		}
		switch task["state"] {
		case "completed":
			result := obj(task, "result")
			if result == nil {
				return nil, errors.New("Invalid task result")
			}
			result["task_id"] = id
			return result, nil
		case "failed", "cancelled", "interrupted":
			return nil, fmt.Errorf("Task %s: %s", id, textOr(task, "error", str(task, "state")))
		case "queued", "running":
		default:
			return nil, errors.New("Invalid task state")
		}
		if sleepContext(ctx, time.Second/2) {
			next, err := s.Get(ctx, a, "/api/task", Object{"id": id})
			if err == nil {
				task = obj(next, "task")
				continue
			}
			if ctx.Err() == nil {
				return nil, fmt.Errorf("Task %s: %w", id, err)
			}
		}
		_, err := s.Post(context.WithoutCancel(ctx), a, "/api/task-cancel", Object{"id": id})
		detail := "requested"
		if err != nil {
			detail = "unconfirmed"
		}
		return nil, fmt.Errorf("Interrupted task %s: cancellation %s; check final state", id, detail)
	}
}
