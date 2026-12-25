//go:build decklab_registry_slice

package stationcore

import (
	"cmp"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/stationtask"
)

type logs struct {
	stationlog.Reader
	index                          *stationlog.Index
	directory, current, connection string
}

func (l logs) close() {
	if l.Root != nil {
		l.Root.Close()
	}
}

var archiveID = regexp.MustCompile(`^[0-9a-f]{24}$`)
var serialName = regexp.MustCompile(`^(?:[0-9a-f]{12}(?:[0-9a-f]{12})?-)*serial-(?:.+-)?(\d{8})\.log$`)

func (s *Station) logsFor(v view, r request) (logs, error) {
	var l logs
	id := r.q.Get("archive_connection")
	if r.q.Has("archive_key") {
		if (r.path != "log" && r.path != "boot-log") || r.q.Get("view") != "preview" ||
			r.connection != "" || r.q.Get("serial") != "" || r.q.Get("key") == "" {
			return l, problem(403, "port archive preview not permitted")
		}
		if !v.live() || !slices.Contains(v.a.archiveKeys(), r.q.Get("archive_key")) ||
			!archiveID.MatchString(id) || id == v.a.id {
			return l, problem(404, "no such archived connection")
		}
		// Read only the named past capture, never the attached board's archive.
		v = view{a: v.a}
	}
	if id != "" && (r.connection != "" || v.b != nil) {
		return l, problem(403, "archive not available to this connection")
	}
	if v.b != nil {
		l.index, l.directory = &v.b.index, v.b.archive
	} else {
		if id != "" && !archiveID.MatchString(id) {
			return l, problem(404, "no such archived connection")
		}
		l.connection = cmp.Or(id, v.a.id)
		l.directory = filepath.Join("_unprovisioned", v.a.temporary, l.connection)
		l.index = &v.a.index
		if l.connection != v.a.id {
			l.index = &stationlog.Index{}
		}
	}
	if id == "" && v.live() {
		f := filepath.Base(v.a.log.snapshot().File)
		if m := serialName.FindStringSubmatch(f); m != nil && m[1] == time.Now().Format("20060102") && stationlog.Kind(f) == "serial" {
			l.current = f
		}
	}
	root, e := stationlog.Directory(s.logs, l.directory)
	if e != nil {
		if errors.Is(e, os.ErrNotExist) && (id == "" || id == v.connection()) {
			l.Files = []stationlog.File{}
			return l, nil
		}
		return l, problem(404, "log unavailable")
	}
	l.Root = root
	l.Files, e = stationlog.Files(root)
	if e != nil || id != "" && id != v.connection() && len(l.Files) == 0 {
		l.close()
		return logs{}, problem(404, "log unavailable")
	}
	return l, nil
}
func (l logs) snapshot(r request, commands bool) ([]stationlog.Boot, []stationlog.Entry, error) {
	return l.index.Snapshot(r.ctx, l.Root, l.Files, stationtask.AllowCommand, commands)
}
func (l logs) boot(r request, id string) (stationlog.Boot, bool, error) {
	boots, _, e := l.snapshot(r, false)
	if e == nil {
		for i, b := range boots {
			if b.Matches(id) {
				return b, i == 0, nil
			}
		}
	}
	return stationlog.Boot{}, false, problem(404, "no such boot")
}

func (s *Station) connections(v view) []object {
	result := []object{}
	parent := filepath.Join("_unprovisioned", v.a.temporary)
	found := false
	dir, e := stationlog.Directory(s.logs, parent)
	if e == nil {
		defer dir.Close()
		if listing, e := dir.Open("."); e == nil {
			entries, _ := listing.Readdirnames(-1)
			listing.Close()
			for _, id := range entries {
				if !archiveID.MatchString(id) {
					continue
				}
				path, e := stationlog.Directory(dir, id)
				if e != nil {
					continue
				}
				files, e := stationlog.Files(path)
				if e != nil || len(files) == 0 {
					path.Close()
					continue
				}
				var size int64
				var last float64
				for _, f := range files {
					size += f.Size
					last = max(last, f.Mtime)
				}
				first := files[len(files)-1]
				start := ""
				if fd, e := first.Open(path); e == nil {
					var b [21]byte
					if _, e = io.ReadFull(fd, b[:]); e == nil && string(b[19:]) == "  " {
						if _, e = time.Parse(stationlog.Clock, string(b[:19])); e == nil {
							start = string(b[:19])
						}
					}
					fd.Close()
				}
				path.Close()
				found = found || id == v.connection()
				result = append(result, object{"id": id, "started": start, "last_seen": last, "size": size, "current": id == v.connection()})
			}
		}
	}
	if !found {
		result = append(result, object{"id": v.connection(), "started": time.Unix(int64(v.a.started), 0).Format(stationlog.Clock), "last_seen": v.a.started, "size": 0, "current": true})
	}
	slices.SortFunc(result, func(a, b object) int {
		return cmp.Or(strings.Compare(text(b, "started"), text(a, "started")), cmp.Compare(b["last_seen"].(float64), a["last_seen"].(float64)), strings.Compare(text(b, "id"), text(a, "id")))
	})
	return result
}
func (s *Station) logAliases(r request, serial string) (map[string]string, error) {
	reply, e := s.registry.Directory(r.ctx, stationtask.DirectoryRequest{Action: "archive-aliases", Serial: optional(serial)})
	if e != nil {
		return nil, e
	}
	aliases := map[string]string{}
	if reply.Aliases != nil {
		for _, x := range *reply.Aliases {
			aliases[x.Kind+"/"+x.Name] = x.Alias
		}
	}
	return aliases, nil
}

// Edit the same alias that was displayed, even if it was set on a former
// kernel-only segment. Leave independently named segments intact.
func bootAliasKey(b *stationlog.Boot, aliases map[string]string) string {
	if _, ok := aliases["boot/"+b.ID]; !ok {
		for _, p := range b.Legacy {
			if _, ok := aliases["boot/"+p.ID]; ok {
				return p.ID
			}
		}
	}
	return b.ID
}

func (s *Station) listing(r request, v view, l logs) (object, error) {
	paged := r.q.Get("view") == "page"
	var offset, limit int64
	if paged {
		var a, b error
		offset, a = number(r.q.Get("offset"), 0, 0, 1<<31-1)
		limit, b = number(r.q.Get("limit"), 10, 1, 50)
		if a != nil || b != nil {
			return nil, stationlog.ErrCursor
		}
	}
	boots, _, e := l.snapshot(r, false)
	if e != nil {
		return nil, e
	}
	connections := []object{}
	if v.serial() != "" {
		aliases, e := s.logAliases(r, v.serial())
		if e != nil {
			return nil, e
		}
		for i, f := range l.Files {
			l.Files[i].Alias = aliases["file/"+f.Name]
		}
		for i := range boots {
			boots[i].Alias = aliases["boot/"+bootAliasKey(&boots[i], aliases)]
		}
	} else if r.connection == "" {
		connections = s.connections(v)
	}
	current := ""
	if r.q.Get("archive_connection") == "" && v.live() && len(boots) > 0 {
		current = boots[0].ID
	}
	result := object{"label": v.key(), "serial": v.serial(), "archive": l.directory, "current_boot": current, "current_serial_log": l.current, "archive_connection": l.connection}
	if paged {
		stationlog.ListingPage(result, boots, l.Files, connections, int(offset), int(limit))
	} else {
		result["boots"], result["files"], result["connections"] = boots, l.Files, connections
	}
	return result, nil
}
func (s *Station) taskLogWindow(r request, v view, l logs, start, end float64) (object, error) {
	hidden, err := s.registry.PrivateSerialWindows(r.ctx, v.serial(), start, end)
	if err != nil {
		return nil, err
	}
	return l.Interval(r.ctx, start, end, hidden...)
}

func logError(e error) error {
	if e == nil {
		return nil
	}
	if errors.Is(e, stationlog.ErrCursor) {
		return problem(400, "invalid archive cursor or range")
	}
	var fail *stationtask.QueueFailure
	if errors.Is(e, stationtask.ErrRegistryLost) || errors.As(e, &fail) {
		return e
	}
	return problem(404, "log unavailable")
}
func (s *Station) archives(r request, v view) (data object, err error) {
	defer func() { err = logError(err) }()
	l, e := s.logsFor(v, r)
	if e != nil {
		return nil, e
	}
	defer l.close()
	q := r.q.Get
	switch r.path {
	case "logs":
		if id := q("task_window"); id != "" {
			if v.serial() == "" || r.connection != "" {
				return nil, problem(403, "serial history not permitted")
			}
			result, e := s.registry.Receipt(r.ctx, stationtask.ReceiptQuery{TaskID: &id, Actor: r.actor, Serial: optional(v.serial()), HideBatches: !r.owner})
			if e != nil {
				return nil, e
			}
			if result.Status != 200 {
				return nil, problem(result.Status, result.Detail)
			}
			t := result.Task
			if t == nil || r.actor != "web" && t.Actor != r.actor {
				return nil, problem(404, "no such task")
			}
			return s.taskLogWindow(r, v, l, max(t.Created, t.Updated-300), t.Updated)
		}
		return s.listing(r, v, l)
	case "commands", "boot-search":
		skip, a := number(q("offset"), 0, 0, 1<<31-1)
		limit, b := number(q("limit"), 20, 1, 50)
		if a != nil || b != nil {
			return nil, stationlog.ErrCursor
		}
		boots, entries, e := l.snapshot(r, r.path == "commands")
		if e != nil {
			return nil, e
		}
		if r.path == "commands" {
			switch q("view") {
			case "history":
				groups := stationlog.Groups(entries)
				length := int64(len(groups))
				return object{"commands": groups[min(skip, length):min(skip+limit, length)], "total": length}, nil
			case "frequent":
				var used []stationlog.Usage
				if v.serial() != "" {
					saved, e := s.registry.Audit(r.ctx, stationtask.AuditRequest{Action: "commands", Serial: v.serial(), Limit: 20})
					if e != nil {
						return nil, e
					}
					if saved.Commands != nil {
						for _, row := range *saved.Commands {
							used = append(used, stationlog.Usage{Command: row.Command, First: row.FirstUsed, Last: row.LastUsed, Uses: row.UseCount})
						}
					}
				}
				return object{"commands": stationlog.Frequent(entries, used, int(limit))}, nil
			default:
				return nil, stationlog.ErrCursor
			}
		}
		result, e := l.Search(r.ctx, boots, r.q, skip, limit)
		if e == nil {
			result["serial"], result["label"] = v.serial(), v.key()
		}
		return result, e
	case "boot-log":
		b, first, e := l.boot(r, q("id"))
		if e != nil {
			return nil, e
		}
		parts := b.PartsFrom(q("id"))
		if q("view") == "preview" {
			return l.Preview(parts, r.q, first && v.live() && q("archive_connection") == "")
		}
		if q("view") == "bytes" {
			off, a := number(q("off"), 0, 0, 1<<63-1)
			limit, b := number(q("limit"), 32768, 1, 65536)
			if a != nil || b != nil || q("tail") != "" && q("tail") != "0" && q("tail") != "1" {
				return nil, stationlog.ErrCursor
			}
			res, e := l.BootWindow(parts, off, limit, q("tail") == "1")
			if e != nil {
				return nil, e
			}
			res["id"], res["view"] = q("id"), "bytes"
			res["current"] = first && v.live() && q("archive_connection") == ""
			return res, nil
		}
		data, e := l.Body(parts)
		if e != nil {
			return nil, e
		}
		res := stationlog.Body(data, 0, int64(len(data)))
		res["id"] = q("id")
		return res, nil
	}
	if q("view") == "live" {
		if v.serial() == "" || r.connection != "" {
			return nil, problem(403, "live preview requires a board grant")
		}
		for _, f := range l.Files {
			if f.Name == l.current || l.current == "" && f.Kind == "serial" && serialName.MatchString(f.Name) {
				return l.Live(f)
			}
		}
		return object{"file": "", "lines": []object{}, "end": 0}, nil
	}
	f, e := stationlog.Lookup(l.Files, q("file"))
	if e != nil {
		return nil, e
	}
	p := stationlog.Part{File: f.Name, End: f.Size}
	switch q("view") {
	case "preview":
		return l.Preview([]stationlog.Part{p}, r.q, l.current == f.Name)
	case "lines":
		off, e := number(q("off"), max(0, f.Size-1), 0, 1<<63-1)
		if e != nil {
			return nil, e
		}
		return l.Lines(f, off)
	}
	off, e := number(q("off"), -1, -1, 1<<63-1)
	if e != nil {
		return nil, e
	}
	if off < 0 {
		off = 0
		if q("full") != "1" {
			off = max(0, f.Size-65536)
		}
	}
	p.Start = min(off, f.Size)
	if q("full") != "1" {
		p.End = min(p.End, p.Start+65536)
	}
	body, e := l.Read(p)
	if e != nil {
		return nil, e
	}
	result := stationlog.Body(body, p.Start, f.Size)
	result["file"] = p.File
	return result, nil
}

func (s *Station) downloadLog(w http.ResponseWriter, r request) error {
	v, e := r.target(s)
	if e != nil {
		return e
	}
	l, e := s.logsFor(v, r)
	if e != nil {
		return e
	}
	defer l.close()
	f, e := stationlog.Lookup(l.Files, r.q.Get("file"))
	if e != nil {
		return logError(e)
	}
	fd, e := f.Open(l.Root)
	if e != nil {
		return logError(e)
	}
	defer fd.Close()
	check := func() bool { return s.current(v) && s.grants.CheckActor(r.ctx, r.actor, r.generation) == nil }
	if !check() {
		return problem(404, "log unavailable")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	w.WriteHeader(200)
	var buf [64 << 10]byte
	for remain := f.Size; remain > 0; {
		n, e := io.ReadFull(fd, buf[:min(int64(len(buf)), remain)])
		if e != nil || !check() {
			panic(http.ErrAbortHandler)
		}
		if _, e := w.Write(buf[:n]); e != nil {
			return nil
		}
		remain -= int64(n)
	}
	return nil
}
func (s *Station) logAlias(r request, v view) (object, error) {
	s.retention.aliases.Lock()
	defer s.retention.aliases.Unlock()
	if v.serial() == "" || v.serial() != text(r.data, "serial") || r.connection != "" {
		return nil, problem(409, "choose an identified board")
	}
	name, kind := text(r.data, "name"), text(r.data, "kind")
	alias, ok := r.data["alias"].(string)
	if !ok || (kind != "file" && kind != "boot") || name == "" || utf8.RuneCountInString(alias) > 80 || strings.ContainsFunc(alias, unicode.IsControl) {
		return nil, problem(400, "invalid log alias")
	}
	l, e := s.logsFor(v, r)
	if e != nil {
		return nil, e
	}
	defer l.close()
	if kind == "boot" {
		var b stationlog.Boot
		b, _, e = l.boot(r, name)
		if e == nil && name == b.ID && len(b.Legacy) != 0 {
			aliases, err := s.logAliases(r, v.serial())
			if err != nil {
				return nil, err
			}
			name = bootAliasKey(&b, aliases)
		}
	} else {
		_, e = stationlog.Lookup(l.Files, name)
	}
	if e != nil || !s.current(v) {
		return nil, problem(404, "log unavailable")
	}
	alias = strings.TrimSpace(alias)
	_, e = s.registry.Identity(r.ctx, stationtask.IdentityRequest{Action: "set-log-alias", Serial: v.serial(), Actor: r.metadataActor(), ArchiveAlias: &stationtask.ArchiveAlias{Kind: kind, Name: name, Alias: alias}})
	s.retention.changed.Add(1)
	return object{"alias": alias}, e
}

func (s *Station) compare(r request) (object, error) {
	if r.connection != "" {
		return nil, problem(403, "board archive access required")
	}
	var selected [2]view
	var raw [2][]byte
	sides := []string{"left", "right"}
	var meta [2]object
	for i, side := range sides {
		key, serial := r.q.Get(side+"_key"), r.q.Get(side+"_serial")
		if key == "" || serial == "" {
			return nil, problem(404, "board unavailable")
		}
		v, e := s.selectView(key, serial, "")
		if e != nil {
			return nil, e
		}
		selected[i] = v
		l, e := s.logsFor(v, r)
		if e != nil {
			return nil, e
		}
		defer l.close()
		b, _, e := l.boot(r, r.q.Get(side+"_id"))
		if e != nil {
			return nil, e
		}
		if b.Size > stationlog.MaxCompare {
			return nil, problem(413, side+" boot exceeds 4 MiB")
		}
		raw[i], e = l.Body(b.Parts)
		if e != nil {
			return nil, logError(e)
		}
		meta[i] = object{"key": key, "serial": serial, "boot": object{
			"id": b.ID, "number": b.Number, "started": b.Started, "ended": b.Ended, "marker": b.Marker, "files": b.Files, "dates": b.Dates, "cross_day": b.CrossDay, "size": b.Size,
		}}
	}
	result, e := stationlog.Compare(raw[0], raw[1])
	if e != nil {
		return nil, problem(413, e.Error())
	}
	if !s.current(selected[0]) || !s.current(selected[1]) {
		return nil, problem(404, "device connection changed")
	}
	result["left"], result["right"] = meta[0], meta[1]
	return result, nil
}
