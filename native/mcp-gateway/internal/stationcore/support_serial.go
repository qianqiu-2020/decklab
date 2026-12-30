//go:build decklab_registry_slice

package stationcore

import (
	"slices"
	"time"

	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/stationtask"
)

// The Web service has a single active grant. Keep only file metadata for it,
// never open descriptors, serial readers, or copies of the log. Its private
// handle is not the capability given to the recipient.
type supportArchive struct {
	handle, directory string
	until             time.Time
	files             []stationlog.File
	lo, hi            string
	hidden            [][2]float64
}

func (s *Station) supportSerial(r request) (object, error) {
	q := r.q.Get
	if handle := q("handle"); handle != "" {
		a := s.supportLog.Load()
		if a == nil || handle != a.handle || !time.Now().Before(a.until) {
			return nil, stationlog.ErrMissing
		}
		after, err := number(q("after"), 0, 0, 1<<53-1)
		if err != nil {
			return nil, stationlog.ErrCursor
		}
		root, err := stationlog.Directory(s.logs, a.directory)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		reader := stationlog.Reader{Root: root, Files: a.files}
		return reader.SupportPage(r.ctx, after, a.lo, a.hi, a.hidden)
	}
	// Never follow an interface name. Pending ports must still be pending on
	// the exact attachment the owner selected when creating the link.
	serial, connection, file, task := q("serial"), q("connection_id"), q("file"), q("task")
	if (serial == "") == (connection == "") || (file == "") == (task == "") ||
		connection != "" && !archiveID.MatchString(connection) {
		return nil, stationlog.ErrCursor
	}
	v, err := s.selectView("", serial, connection)
	if err != nil || v.serial() != serial {
		return nil, stationlog.ErrMissing
	}
	l, err := s.logsFor(v, r)
	if err != nil {
		return nil, err
	}
	defer l.close()
	a := &supportArchive{handle: randomID(), directory: l.directory}
	var start, end float64
	if task != "" {
		if serial == "" || !archiveID.MatchString(task) {
			return nil, stationlog.ErrCursor
		}
		result, err := s.registry.Receipt(r.ctx, stationtask.ReceiptQuery{TaskID: &task, Actor: "web", Serial: &serial, HideBatches: true})
		if err != nil {
			return nil, err
		}
		t := result.Task
		if result.Status != 200 || t == nil || t.ID != task || !t.IsFlashTask() ||
			len(t.BoardTargets) != 1 || t.BoardTargets[0] != serial {
			return nil, stationlog.ErrMissing
		}
		start, end = t.Created, t.Updated
		if t.State == "running" || t.State == "queued" {
			end = float64(time.Now().Unix())
		}
		a.lo, a.hi = time.Unix(int64(start), 0).Format(stationlog.Clock), time.Unix(int64(end), 0).Format(stationlog.Clock)
	}
	var size int64
	for _, f := range slices.Backward(l.Files) {
		if f.Size <= 0 || f.Kind != "serial" || !serialName.MatchString(f.Name) {
			continue
		}
		if file != "" {
			if f.Name != file {
				continue
			}
			day, err := time.ParseInLocation(time.DateOnly, f.Date, time.Local)
			if err != nil {
				return nil, stationlog.ErrMissing
			}
			start, end = float64(day.Unix()), float64(day.AddDate(0, 0, 1).Unix()-1)
		} else if f.Date < a.lo[:10] || f.Date > a.hi[:10] {
			continue
		}
		a.files = append(a.files, f)
		size += f.Size
	}
	if size == 0 {
		return nil, stationlog.ErrMissing
	}
	if serial != "" {
		a.hidden, err = s.registry.PrivateSerialWindows(r.ctx, serial, start, end)
		if err != nil {
			return nil, err
		}
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	a.until = time.Now().Add(31 * time.Minute)
	s.supportLog.Store(a)
	return object{"handle": a.handle, "size": size, "from": start, "to": end}, nil
}
