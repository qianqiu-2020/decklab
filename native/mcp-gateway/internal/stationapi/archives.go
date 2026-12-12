package stationapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/unicode"
)

const maxCursor = (1 << 53) - 1

// Clients may split a valid UTF-8 sequence between two byte windows. The text
// view uses a single replacement for an incomplete suffix; cursors stay binary.
func displayText(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	text, _ := unicode.UTF8.NewDecoder().Bytes(raw)
	return string(text)
}

func scope(args Object) Object {
	q := Object{}
	if id := str(args, "archive_connection"); id != "" {
		q["archive_connection"] = id
	}
	return q
}

func (s *Session) Logs(ctx context.Context, a Attachment, args Object) (Object, error) {
	return s.Get(ctx, a, "/api/logs", scope(args))
}

func (s *Session) Boot(ctx context.Context, a Attachment, args Object) (Object, error) {
	offset, err := integer(args, "offset", 0, 0, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	limit, err := integer(args, "limit", 32768, 1, 65536)
	if err != nil {
		return nil, err
	}
	q := scope(args)
	q["id"] = args["boot_id"]
	r, err := s.Get(ctx, a, "/api/boot-log", q)
	if err != nil {
		return nil, err
	}
	data, ok := r["data_b64"].(string)
	raw, err := base64.StdEncoding.DecodeString(data)
	if !ok || err != nil || strings.ContainsAny(data, "\n\r") {
		return nil, errors.New("Invalid archived boot")
	}
	delete(r, "data_b64")
	start := min(offset, len(raw))
	part := raw[start : start+min(len(raw)-start, limit)]
	r["data"], r["start_off"], r["off"], r["size"], r["more"] = displayText(part), offset, offset+len(part), len(raw), offset+len(part) < len(raw)
	return r, nil
}

func page(args Object) (Object, error) {
	offset, err := integer(args, "offset", 0, 0, math.MaxInt32)
	if err != nil {
		return nil, err
	}
	limit, err := integer(args, "limit", 20, 1, 50)
	if err != nil {
		return nil, err
	}
	q := scope(args)
	q["offset"], q["limit"] = offset, limit
	return q, nil
}

func (s *Session) SearchBoots(ctx context.Context, a Attachment, args Object) (Object, error) {
	q, err := page(args)
	if err != nil {
		return nil, err
	}
	q["q"] = args["query"]
	for _, k := range []string{"since", "until", "anchor_file"} {
		if str(args, k) != "" {
			q[k] = args[k]
		}
	}
	if has(q, "anchor_file") != (args["anchor_off"] != nil) {
		return nil, errors.New("Supply anchor_file and anchor_off together from the first page")
	}
	if has(q, "anchor_file") {
		n, err := integer(args, "anchor_off", 0, 0, maxCursor)
		if err != nil {
			return nil, err
		}
		q["anchor_off"] = n
	}
	for _, k := range []string{"recent", "count"} {
		if args[k] == true {
			q[k] = 1
		}
	}
	return s.Get(ctx, a, "/api/boot-search", q)
}

func (s *Session) ArchiveLog(ctx context.Context, a Attachment, args Object) (Object, error) {
	n, err := integer(args, "offset", 0, 0, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	q := scope(args)
	q["file"], q["view"], q["off"] = args["file"], "lines", n
	return s.Get(ctx, a, "/api/log", q)
}

func one(v any) bool { return v == "1" || v == json.Number("1") }

func previewCursor(q Object, value any) error {
	if value == nil {
		return nil
	}
	c, ok := value.(Object)
	if !ok {
		return errors.New("Use the archive cursor object from the previous response")
	}
	switch {
	case len(c) == 0:
		return nil
	case len(c) == 1 && (has(c, "seek") || has(c, "after")):
		k := "seek"
		if has(c, "after") {
			k = "after"
		}
		n, err := integer(c, k, 0, 0, maxCursor)
		if err != nil {
			return err
		}
		q[k] = n
	case len(c) == 1 && one(c["tail"]):
		q["tail"] = 1
	case has(c, "file") && has(c, "off") && (len(c) == 2 || len(c) == 3 && has(c, "before")):
		if str(c, "file") == "" || !optional(q, "file", c["file"]) {
			return errors.New("The cursor must refer to a file in this archive")
		}
		if _, err := integer(c, "off", 0, 0, maxCursor); err != nil {
			return err
		}
		q["file"], q["off"] = c["file"], c["off"]
		if has(c, "before") {
			if !one(c["before"]) {
				return errors.New("Use before=1 from the previous cursor")
			}
			q["before"] = 1
		}
	default:
		return errors.New("Use a previous/next cursor, one seek or after byte position, or tail=1")
	}
	return nil
}
func (s *Session) LogPreview(ctx context.Context, a Attachment, args Object) (Object, error) {
	if (str(args, "file") == "") == (str(args, "boot_id") == "") {
		return nil, errors.New("Choose one archive file or boot ID from list_logs")
	}
	q := scope(args)
	q["view"] = "preview"
	path := "/api/log"
	if str(args, "boot_id") != "" {
		path = "/api/boot-log"
		q["id"] = args["boot_id"]
	} else {
		q["file"] = args["file"]
	}
	if err := previewCursor(q, args["cursor"]); err != nil {
		return nil, err
	}
	if args["complete_small"] == true {
		q["complete"] = "auto"
	}
	return s.Get(ctx, a, path, q)
}

func (s *Session) TaskLog(ctx context.Context, a Attachment, args Object) (Object, error) {
	if str(args, "task_id") == "" {
		return nil, errors.New("Use the original task ID from get_task or list_tasks")
	}
	return s.Get(ctx, a, "/api/logs", Object{"task_window": args["task_id"]})
}
func (s *Session) LivePreview(ctx context.Context, a Attachment, args Object) (Object, error) {
	tail, err := integer(args, "tail_lines", 0, 0, 2000)
	if err != nil {
		return nil, err
	}
	grep := str(args, "grep")
	var match *regexp.Regexp
	if grep != "" {
		if utf8.RuneCountInString(grep) > 200 {
			return nil, errors.New("grep must be a string of at most 200 characters")
		}
		words := []string{}
		for word := range strings.SplitSeq(grep, "|") {
			if word != "" {
				words = append(words, regexp.QuoteMeta(word))
			}
		}
		if len(words) == 0 {
			return nil, errors.New("grep needs at least one non-empty substring")
		}
		match, err = regexp.Compile("(?i)" + strings.Join(words, "|"))
		if err != nil {
			return nil, errors.New("Invalid log filter")
		}
	}
	r, err := s.Get(ctx, a, "/api/log", Object{"view": "live"})
	lines := list(r, "lines")
	if err != nil || lines == nil || (match == nil && tail == 0) {
		return r, err
	}
	if match != nil {
		keep := lines[:0]
		for _, v := range lines {
			if row, ok := v.(Object); ok && match.MatchString(str(row, "text")) {
				keep = append(keep, v)
			}
		}
		lines = keep
	}
	if tail != 0 {
		lines = lines[max(0, len(lines)-tail):]
	}
	r["lines"], r["filtered"] = lines, Object{"tail_lines": tail, "grep": grep, "returned": len(lines)}
	return r, nil
}

func (s *Session) LogDownload(ctx context.Context, a Attachment, args Object) (Object, error) {
	logs, err := s.Logs(ctx, a, args)
	if err != nil {
		return nil, err
	}
	file := str(args, "file")
	for _, v := range list(logs, "files") {
		row, _ := v.(Object)
		if row["name"] != file || file == "" {
			continue
		}
		path := "/api/log?key=" + url.QueryEscape(a.Key) + "&file=" + url.QueryEscape(file) + "&download=1"
		for _, f := range [][2]string{{"archive_connection", str(args, "archive_connection")}, {"serial", a.Serial}, {"connection_id", a.Connection}} {
			if f[1] != "" {
				path += "&" + f[0] + "=" + url.QueryEscape(f[1])
			}
		}
		return Object{"file": file, "size": row["size"], "download_path": path}, nil
	}
	return nil, errors.New("Log file is unavailable in this capture")
}

func (s *Session) LogLine(ctx context.Context, a Attachment, args Object) (Object, error) {
	offset, err := integer(args, "offset", 0, 0, maxCursor)
	if err != nil {
		return nil, err
	}
	page, err := s.ArchiveLog(ctx, a, args)
	if err != nil {
		return nil, err
	}
	if pos, ok := number64(page, "focus"); !ok || int(pos) != offset {
		return nil, errors.New("Log position must be the start of an existing line")
	}
	target, connection := a.Serial, str(args, "archive_connection")
	if target == "" {
		target = a.Key
		if connection == "" {
			connection = a.Connection
		}
	}
	name := str(args, "file")
	path := "/#device=" + strings.ReplaceAll(url.QueryEscape(target), "+", "%20") + "&log=" + url.QueryEscape(name) + "&at=" + strconv.Itoa(offset)
	if connection != "" {
		path += "&connection=" + url.QueryEscape(connection)
	}
	if boot := str(args, "boot_id"); boot != "" {
		q := scope(args)
		q["id"], q["view"], q["file"], q["off"] = boot, "preview", name, offset
		r, err := s.Get(ctx, a, "/api/boot-log", q)
		if err != nil {
			return nil, err
		}
		found := false
		for _, v := range list(r, "lines") {
			row, _ := v.(Object)
			if off, ok := number64(row, "off"); ok && int(off) == offset && (row["file"] == name || !has(row, "file") && r["file"] == name) {
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("Log position is outside the requested boot")
		}
		path += "&boot=" + url.QueryEscape(boot)
	}
	return Object{"path": path}, nil
}
func (s *Session) ArchivedCommands(ctx context.Context, a Attachment, args Object) (Object, error) {
	q, err := page(args)
	if err != nil {
		return nil, err
	}
	q["view"] = textOr(args, "view", "history")
	return s.Get(ctx, a, "/api/commands", q)
}
func (s *Session) RecordedCommands(ctx context.Context, a Attachment, _ Object) (Object, error) {
	return s.Get(ctx, a, "/api/commands", nil)
}
