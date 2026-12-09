package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"unicode/utf8"
)

type CommandRequest struct {
	RequestID string         `json:"request_id"`
	Kind      string         `json:"kind"`
	Args      map[string]any `json:"args"`
}

type Command struct {
	ID           string          `json:"id"`
	AllocationID string          `json:"allocation_id"`
	Kind         string          `json:"kind"`
	Status       string          `json:"status"`
	Result       *map[string]any `json:"result,omitempty"`
}

func (s *Store) Submit(ctx context.Context, token, id string, request CommandRequest) (Command, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (Command, error) {
		var empty Command
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return empty, err
		}
		if !requestID.MatchString(request.RequestID) {
			return empty, invalid("invalid-request-id")
		}
		if !validText(request.Kind, 128) {
			return empty, invalid("invalid-text")
		}
		if err := s.expire(ctx, tx); err != nil {
			return empty, err
		}
		target, err := allocation(ctx, tx, project, id)
		if err != nil {
			return empty, err
		}
		var priorID, priorKind, priorHash string
		err = tx.QueryRowContext(ctx, "SELECT id,kind,args_hash FROM commands WHERE allocation=? AND request_key=?",
			id, request.RequestID).Scan(&priorID, &priorKind, &priorHash)
		if err == nil {
			payload, err := canonicalJSON(request.Args)
			if err != nil {
				return empty, err
			}
			if priorKind != request.Kind || priorHash != digest(payload) {
				return empty, &Error{409, "request-conflict"}
			}
			return commandResult(ctx, tx, id, priorID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		if target.Node != nil && target.State != "released" {
			var revoked bool
			if err := tx.QueryRowContext(ctx, "SELECT revoked FROM nodes WHERE id=?", *target.Node).Scan(&revoked); err != nil {
				return empty, err
			}
			if revoked {
				return empty, &Error{409, "node-revoked-operator-recovery"}
			}
		}
		if err := validateCommand(request, target.Capabilities); err != nil {
			return empty, err
		}
		for _, key := range []string{"session_id", "task_id"} {
			if value, ok := request.Args[key]; ok {
				var owned bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM handles WHERE allocation=? AND kind=? AND value=?)`,
					id, key, value).Scan(&owned); err != nil {
					return empty, err
				}
				if !owned {
					return empty, &Error{403, "handle-not-in-allocation"}
				}
			}
		}
		state := target.State
		if request.Kind == "release" {
			if state == "releasing" {
				return empty, &Error{409, "release-in-progress"}
			}
			var pendingID string
			err := tx.QueryRowContext(ctx, "SELECT id FROM commands WHERE allocation=? AND kind='claim' AND status='queued'", id).Scan(&pendingID)
			if err == nil {
				if err := unissued(ctx, tx, id, pendingID); err != nil {
					return empty, err
				}
				state = "queued"
			} else if !errors.Is(err, sql.ErrNoRows) {
				return empty, err
			}
			if state == "queued" || state == "released" {
				state = "released"
			} else {
				state = "releasing"
			}
			if _, err := tx.ExecContext(ctx, "UPDATE allocations SET state=? WHERE id=?", state, id); err != nil {
				return empty, err
			}
		} else if state != "active" {
			if state != "recovery" || !slices.Contains([]string{"terminal-read", "terminal-close", "task-get"}, request.Kind) {
				return empty, &Error{409, "allocation-not-active"}
			}
			if request.Kind == "terminal-read" && target.Expires <= s.now().Unix() {
				return empty, &Error{409, "allocation-expired"}
			}
		}
		if request.Kind == "task-serial-log" && !target.TaskSerialArchive {
			return empty, &Error{409, "station-archive-unsupported"}
		}
		status := "queued"
		if state == "released" {
			status = "ok"
		}
		cid, err := s.enqueue(ctx, tx, id, target.Node, request.Kind, request.Args, request.RequestID, status)
		if err != nil {
			return empty, err
		}
		s.pendingProjects = append(s.pendingProjects, project)
		return commandResult(ctx, tx, id, cid)
	})
}

func commandResult(ctx context.Context, tx *sql.Tx, id, cid string) (Command, error) {
	var result Command
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT id,allocation,kind,status,result FROM commands WHERE id=? AND allocation=?", cid, id).
		Scan(&result.ID, &result.AllocationID, &result.Kind, &result.Status, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, &Error{404, "command-not-found"}
	}
	if err != nil {
		return result, err
	}
	var payload map[string]any
	err = decodeJSON(raw, &payload)
	result.Result = &payload
	return result, err
}

func (s *Store) Result(ctx context.Context, token, id, cid string) (Command, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (Command, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return Command{}, err
		}
		if _, err := allocation(ctx, tx, project, id); err != nil {
			return Command{}, err
		}
		if err := s.expire(ctx, tx); err != nil {
			return Command{}, err
		}
		return commandResult(ctx, tx, id, cid)
	})
}

func (s *Store) Commands(ctx context.Context, token, id string) ([]Command, error) {
	return transaction(ctx, s, func(tx *sql.Tx) ([]Command, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return nil, err
		}
		if _, err := allocation(ctx, tx, project, id); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, "SELECT id,allocation,kind,status FROM commands WHERE allocation=? ORDER BY rowid DESC LIMIT 200", id)
		return readRows(rows, err, func(row *sql.Rows) (Command, error) {
			var command Command
			err := row.Scan(&command.ID, &command.AllocationID, &command.Kind, &command.Status)
			return command, err
		})
	})
}

var commandFields = map[string]struct{ required, optional []string }{
	"renew":              {required: []string{"ttl"}},
	"release":            {},
	"flash-capabilities": {},
	"flash-selection":    {[]string{"task_id", "layout_digest", "preview"}, []string{"selections", "plan_id"}},
	"task-start":         {[]string{"kind"}, []string{"params"}},
	"task-get":           {required: []string{"task_id"}},
	"task-serial-log":    {[]string{"task_id"}, []string{"cursor"}},
	"terminal-open":      {required: []string{"channel"}},
	"terminal-read":      {[]string{"session_id"}, []string{"offset"}},
	"terminal-write":     {required: []string{"session_id", "text"}},
	"terminal-close":     {required: []string{"session_id"}},
}

var revisionHex = regexp.MustCompile(`^[a-f0-9]{64}$`)

func fieldsMatch(value map[string]any, required, optional []string) bool {
	if value == nil {
		return false
	}
	for _, k := range required {
		if _, ok := value[k]; !ok {
			return false
		}
	}
	for k := range value {
		if !slices.Contains(required, k) && !slices.Contains(optional, k) {
			return false
		}
	}
	return true
}

func validateCommand(request CommandRequest, allowed []string) error {
	args := request.Args
	fields, exists := commandFields[request.Kind]
	if !exists {
		return invalid("unknown-operation")
	}
	if !fieldsMatch(args, fields.required, fields.optional) {
		return invalid("invalid-fields")
	}
	switch request.Kind {
	case "renew":
		ttl, err := number(args["ttl"])
		if err != nil || !validTTL(ttl) {
			return invalid("invalid-ttl")
		}
	case "task-start":
		kind, _ := args["kind"].(string)
		if !validText(kind, 64) {
			return invalid("invalid-text")
		}
		cap := kind
		if slices.Contains([]string{"flash-preview", "flash", "image-download"}, kind) {
			cap = "flash"
		}
		_, paramsOK := args["params"].(map[string]any)
		_, paramsSet := args["params"]
		if !slices.Contains(allowed, cap) || paramsSet && !paramsOK {
			return &Error{403, "task-not-authorized"}
		}
	case "flash-capabilities", "flash-selection":
		if !slices.Contains(allowed, "flash") {
			return &Error{403, "flash-not-authorized"}
		}
		if request.Kind == "flash-selection" {
			if err := validateSelection(args); err != nil {
				return err
			}
		}
	case "task-serial-log":
		if !slices.Contains(allowed, "serial") {
			return &Error{403, "serial-log-not-authorized"}
		}
		if raw, present := args["cursor"]; present {
			cursor, _ := raw.(map[string]any)
			if !fieldsMatch(cursor, []string{"offset", "revision"}, nil) {
				return invalid("invalid-fields")
			}
			offset, err := number(cursor["offset"])
			revision, _ := cursor["revision"].(string)
			if err != nil || offset < 0 || offset > (1<<53)-1 || !revisionHex.MatchString(revision) {
				return invalid("invalid-log-cursor")
			}
		}
	case "terminal-open":
		channel, _ := args["channel"].(string)
		if !slices.Contains([]string{"serial", "ssh", "adb"}, channel) || !slices.Contains(allowed, channel) {
			return &Error{403, "terminal-not-authorized"}
		}
	case "terminal-write":
		input, ok := args["text"].(string)
		if !ok || utf8.RuneCountInString(input) > 65536 {
			return invalid("invalid-terminal-input")
		}
	}
	for _, field := range []string{"session_id", "task_id"} {
		if raw, present := args[field]; present {
			value, _ := raw.(string)
			if !validText(value, 128) {
				return invalid("invalid-text")
			}
		}
	}
	if raw, present := args["offset"]; present {
		offset, err := number(raw)
		if err != nil || offset < 0 {
			return invalid("invalid-offset")
		}
	}
	return nil
}

func validateSelection(args map[string]any) error {
	layout, _ := args["layout_digest"].(string)
	if !validText(layout, 128) {
		return invalid("invalid-text")
	}
	preview, ok := args["preview"].(bool)
	if !ok {
		return invalid("invalid-flash-selection")
	}
	_, hasPlan := args["plan_id"]
	if preview {
		if selections, present := args["selections"]; present {
			if _, ok := selections.([]any); !ok {
				return invalid("invalid-flash-selection")
			}
		}
		if hasPlan {
			return invalid("invalid-flash-selection")
		}
		return nil
	}
	plan, _ := args["plan_id"].(string)
	if _, selections := args["selections"]; selections || plan == "" {
		return invalid("invalid-flash-selection")
	}
	if !validText(plan, 128) {
		return invalid("invalid-text")
	}
	return nil
}
