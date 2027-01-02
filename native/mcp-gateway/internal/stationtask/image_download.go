package stationtask

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

const imageDownloadKind = "image-download"
const imageDownloadTarget = "image-downloads"

type imageDownloadRequest struct {
	Action      string   `json:"action"`
	Actor       string   `json:"actor"`
	ClientID    string   `json:"client_id"`
	Serial      *string  `json:"serial"`
	RequestID   string   `json:"request_id"`
	InputDigest string   `json:"input_digest"`
	Digests     []string `json:"digests"`
	Active      int      `json:"active"`
	Limit       int      `json:"limit"`
	Closing     bool     `json:"closing"`
	History     bool     `json:"history"`
	desktopTransition
	Progress json.RawMessage `json:"progress"`
}

type imageDownloadMatch struct {
	Digest     string  `json:"input_digest"`
	TaskID     string  `json:"id"`
	ArtifactID *string `json:"artifact_id"`
	Size       *int64  `json:"size"`
}

type imageDownloadReply struct {
	TaskID    *string               `json:"task_id,omitempty"`
	Replayed  bool                  `json:"replayed,omitempty"`
	Changed   *bool                 `json:"changed,omitempty"`
	Matches   *[]imageDownloadMatch `json:"matches,omitempty"`
	Artifacts *[]string             `json:"artifacts,omitempty"`
	Tasks     *[]string             `json:"tasks,omitempty"`
}

var invalidImageDownload = &QueueFailure{400, "invalid image download registry request"}

func hostedImageTask(ctx context.Context, tx *sql.Tx, request imageDownloadRequest, serial, kind, connectionID string) (imageDownloadReply, error) {
	reply := imageDownloadReply{}
	snapshot, savedKind, err := imageAdmission(ctx, tx, request)
	if err != nil {
		return reply, err
	}
	plan, err := admit(snapshot)
	if err != nil {
		return reply, err
	}
	switch plan.Action {
	case "replay":
		if savedKind == kind {
			return imageDownloadReply{TaskID: &plan.TaskID, Replayed: true}, nil
		}
		return reply, imageRequestConflict
	case "conflict":
		return reply, imageRequestConflict
	case "stopping":
		return reply, &QueueFailure{503, "collector is stopping"}
	case "busy":
		return reply, &QueueFailure{429, "too many active tasks"}
	}
	client := request.ClientID
	if request.Actor != "web" {
		client = ""
	}
	now := desktopJournalTime()
	if _, err := tx.ExecContext(ctx, `INSERT INTO tasks
		(id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
		VALUES (?,?,?,?,'queued','{}','{"_task_outcome":"not-issued"}','',?,?,0)`,
		plan.TaskID, kind, request.Actor, client, now, now); err != nil {
		return reply, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_targets (task_id,serial,connection_id) VALUES (?,?,?)",
		plan.TaskID, serial, connectionID); err != nil {
		return reply, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO flash_requests (actor,request_id,input_digest,task_id) VALUES (?,?,?,?)",
		request.Actor, request.RequestID, request.InputDigest, plan.TaskID); err != nil {
		return reply, err
	}
	return imageDownloadReply{TaskID: &plan.TaskID}, nil
}

const matchingImageDownloads = `
	SELECT DISTINCT r.input_digest,t.id,a.id,a.size,t.state,t.created
	FROM flash_requests r JOIN tasks t ON t.id=r.task_id
	LEFT JOIN transfer_artifacts a ON a.id=json_extract(t.result,'$.artifact.id')
	WHERE r.actor=? AND t.actor=r.actor AND t.kind='image-download'
	AND ((t.state='completed' AND a.actor=r.actor AND a.direction='upload'
	AND a.state IN ('ready','claimed') AND a.sha256=json_extract(t.result,'$.artifact.sha256'))
	OR (t.state IN ('queued','running') AND t.cancel_requested=0))`

var imageRequestConflict = &QueueFailure{409, "task request ID was already used with different input"}

func imageAdmission(ctx context.Context, tx *sql.Tx, req imageDownloadRequest) (admissionSnapshot, string, error) {
	snap := admissionSnapshot{Active: req.Active, Limit: req.Limit, Closing: req.Closing, SubmittedDigest: req.InputDigest}
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind FROM flash_requests r
		JOIN tasks t ON t.id=r.task_id WHERE r.actor=? AND r.request_id=? AND t.actor=r.actor`,
		req.Actor, req.RequestID).Scan(&snap.ExistingID, &snap.ExistingDigest, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return snap, kind, err
}

func appendImageKeys(args []any, values []string) ([]any, string) {
	for _, value := range values {
		args = append(args, value)
	}
	return args, strings.Repeat("?,", len(values)-1) + "?"
}

func downloadMatchList(ctx context.Context, conn *sql.Conn, req imageDownloadRequest) (imageDownloadReply, error) {
	args, placeholders := appendImageKeys([]any{req.Actor}, req.Digests)
	rows, err := conn.QueryContext(ctx, matchingImageDownloads+" AND r.input_digest IN ("+placeholders+
		") ORDER BY t.state='completed' DESC,t.created DESC,t.id DESC", args...)
	if err != nil {
		return imageDownloadReply{}, err
	}
	defer rows.Close()
	result := []imageDownloadMatch{}
	for rows.Next() {
		var state string
		var created float64
		var row imageDownloadMatch
		if err := rows.Scan(&row.Digest, &row.TaskID, &row.ArtifactID, &row.Size, &state, &created); err != nil {
			return imageDownloadReply{}, err
		}
		result = append(result, row)
	}
	return imageDownloadReply{Matches: &result}, rows.Err()
}

func bindImageDownload(ctx context.Context, tx *sql.Tx, req imageDownloadRequest) (imageDownloadReply, error) {
	saved, kind, err := imageAdmission(ctx, tx, req)
	if err != nil {
		return imageDownloadReply{}, err
	}
	if saved.ExistingID != "" {
		if kind != imageDownloadKind || subtle.ConstantTimeCompare([]byte(saved.ExistingDigest), []byte(req.InputDigest)) != 1 {
			return imageDownloadReply{}, imageRequestConflict
		}
		return imageDownloadReply{TaskID: &saved.ExistingID, Replayed: true}, nil
	}
	args, placeholders := appendImageKeys([]any{req.Actor, req.TaskID}, req.Digests)
	var match imageDownloadMatch
	var state string
	var created float64
	err = tx.QueryRowContext(ctx, matchingImageDownloads+" AND t.id=? AND r.input_digest IN ("+placeholders+") LIMIT 1",
		args...).Scan(&match.Digest, &match.TaskID, &match.ArtifactID, &match.Size, &state, &created)
	changed := false
	if errors.Is(err, sql.ErrNoRows) {
		return imageDownloadReply{Changed: &changed}, nil
	}
	if err != nil {
		return imageDownloadReply{}, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO flash_requests (actor,request_id,input_digest,task_id) VALUES (?,?,?,?)",
		req.Actor, req.RequestID, req.InputDigest, req.TaskID)
	changed = true
	return imageDownloadReply{TaskID: &req.TaskID, Changed: &changed}, err
}

func imageLibraryRows(ctx context.Context, conn *sql.Conn, req imageDownloadRequest) (imageDownloadReply, error) {
	var args []any
	artifactScope, taskScope := "1=1", "1=1"
	if req.Actor != "web" {
		args = append(args, req.Actor)
		artifactScope, taskScope = "actor=?", "t.actor=?"
		if req.Serial != nil {
			args = append(args, *req.Serial)
			artifactScope += " AND serial=?"
			taskScope += " AND s.serial=?"
		}
	}
	tasks := "SELECT DISTINCT t.id FROM tasks t JOIN task_targets s ON s.task_id=t.id WHERE " + taskScope +
		" AND t.kind IN ('image-download','image-prepare')"
	if req.History {
		tasks += " ORDER BY t.created DESC,t.id DESC LIMIT 20"
	} else {
		tasks += " AND t.state IN ('queued','running') ORDER BY t.created DESC LIMIT 10"
	}
	ids, err := imageIDs(ctx, conn, tasks, args)
	if err != nil {
		return imageDownloadReply{}, err
	}
	reply := imageDownloadReply{Tasks: &ids}
	if !req.History {
		// One interrupted preparation can block new work across the station.
		// Keep its package reachable even after more recent uploads fill the list.
		artifacts, err := imageIDs(ctx, conn, "SELECT id FROM transfer_artifacts WHERE "+artifactScope+
			` AND direction='upload' AND state IN ('ready','claimed')
			ORDER BY EXISTS(SELECT 1 FROM flash_resource_holds h WHERE h.task_id=transfer_artifacts.task_id
				AND h.state='recovery' AND h.resource GLOB '`+imageCacheResource+`*') DESC,
				updated DESC, id DESC LIMIT 100`, args)
		if err != nil {
			return imageDownloadReply{}, err
		}
		reply.Artifacts = &artifacts
	}
	return reply, nil
}

func imageIDs(ctx context.Context, conn *sql.Conn, query string, args []any) ([]string, error) {
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result = append(result, id)
	}
	return result, rows.Err()
}

type imageDownloadInfo struct {
	Name        string `json:"name"`
	Transport   string `json:"transport"`
	Redirects   *int   `json:"redirects"`
	HTTPStatus  *int   `json:"http_status"`
	Reservation *int64 `json:"cache_reservation_bytes"`
	Declared    *int64 `json:"declared_bytes"`
	Checksum    string `json:"checksum"`
}

type cachedImage struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Serial string `json:"serial"`
	Size   int64  `json:"size"`
	State  string `json:"state"`
	SHA256 string `json:"sha256"`
}

type imageDownloadResult struct {
	Download *imageDownloadInfo `json:"download"`
	Artifact *cachedImage       `json:"artifact"`
	// The original follow-on preparation task is the public task receipt.
	Preparation json.RawMessage `json:"preparation_task"`
}

type imageTaskProgress struct {
	Done   int64  `json:"done"`
	Total  int64  `json:"total"`
	Phase  string `json:"phase"`
	Stages []struct {
		Phase string `json:"phase"`
		AtMS  int64  `json:"at_ms"`
	} `json:"stages"`
}

func imageDownloadPhase(phase string) bool {
	switch phase {
	case "resolving-image-host", "connecting-image-server", "checking-image-tls", "connecting-organization-tls",
		"waiting-image-response", "following-image-redirect", "reserving-image-cache", "image-download",
		"sealing-image-cache", "image-ready":
		return true
	}
	return false
}

func validateImageProgress(raw json.RawMessage, validPhase func(string) bool) bool {
	var p imageTaskProgress
	if !decodeTransferDocument(raw, &p) || !validPhase(p.Phase) || p.Done < 0 || p.Total < 0 ||
		(p.Total != 0 && p.Done > p.Total) || len(p.Stages) > 16 {
		return false
	}
	for _, step := range p.Stages {
		if !validPhase(step.Phase) || step.AtMS <= 0 {
			return false
		}
	}
	return true
}

func validImageName(name string) bool {
	return len(name) > 0 && len(name) <= 255 && !strings.ContainsAny(name, "/\\") &&
		!strings.ContainsFunc(name, func(c rune) bool { return c < 32 || c == 127 })
}

func validateDownloadResult(raw json.RawMessage, complete bool) (*imageDownloadResult, error) {
	var data imageDownloadResult
	if !decodeTransferDocument(raw, &data) || data.Download == nil {
		return nil, invalidImageDownload
	}
	info := data.Download
	if (info.Name != "" && !validImageName(info.Name)) ||
		(info.Transport != "" && info.Transport != "http" && info.Transport != "verified-https" && info.Transport != "organization-https") ||
		(info.Redirects != nil && (*info.Redirects < 0 || *info.Redirects > 5)) ||
		(info.HTTPStatus != nil && (*info.HTTPStatus < 100 || *info.HTTPStatus > 599)) ||
		(info.Reservation != nil && *info.Reservation <= 0) || (info.Declared != nil && (*info.Declared <= 0 ||
		info.Reservation == nil || *info.Reservation != *info.Declared)) ||
		(info.Checksum != "" && info.Checksum != "matched" && info.Checksum != "calculated") {
		return nil, invalidImageDownload
	}
	if complete {
		a := data.Artifact
		if a == nil || !taskReceiptID.MatchString(a.ID) || !validImageName(a.Name) || a.Size <= 0 ||
			a.State != "ready" || !desktopDigest.MatchString(a.SHA256) || info.Checksum == "" || (info.Name != "" && info.Name != a.Name) ||
			info.HTTPStatus == nil || *info.HTTPStatus != 200 {
			return nil, invalidImageDownload
		}
	} else if data.Artifact != nil || len(data.Preparation) > 0 {
		return nil, invalidImageDownload
	}
	return &data, nil
}

func imageJournalTransition(ctx context.Context, tx *sql.Tx, req imageDownloadRequest) (imageDownloadReply, error) {
	reply := imageDownloadReply{}
	var actor, serial, state string
	var stored sql.NullString
	row := request{Kind: imageDownloadKind, Event: req.Event, Entered: req.Entered, Cancelled: req.Cancelled}
	err := tx.QueryRowContext(ctx, `SELECT t.actor,s.serial,t.state,t.result FROM tasks t JOIN task_targets s
		ON s.task_id=t.id WHERE t.id=? AND t.kind=? AND s.connection_id=?`,
		req.TaskID, imageDownloadKind, imageDownloadTarget).Scan(&actor, &serial, &state, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return reply, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return reply, err
	}
	changed := false
	reply.Changed = &changed
	if state != "running" && state != "queued" {
		return reply, nil
	}
	result, err := readJournalResult(stored)
	if err != nil {
		return reply, err
	}
	row.State, row.Outcome = state, journalOutcome(result)
	now := desktopJournalTime()
	if req.Event == "update" {
		if state != "running" {
			return reply, &QueueFailure{409, "task changed before dispatch"}
		}
		if len(req.Progress) > 0 {
			if !validateImageProgress(req.Progress, imageDownloadPhase) {
				return reply, invalidImageDownload
			}
			_, err = tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(req.Progress), now, req.TaskID)
			changed = true
			return reply, err
		}
		if req.Outcome != "" {
			if (req.Outcome != "observed" && req.Outcome != "verified") || row.Outcome != "issued" {
				return reply, invalidImageDownload
			}
			row.Outcome = req.Outcome
		}
		if len(req.Result) > 0 {
			if _, err := validateDownloadResult(req.Result, false); err != nil {
				return reply, err
			}
			if err := json.Unmarshal(req.Result, &result); err != nil {
				return reply, invalidImageDownload
			}
		}
	} else if req.Event == "complete" {
		data, err := validateDownloadResult(req.Result, true)
		if err != nil {
			return reply, err
		}
		a, err := readArtifact(ctx, tx, data.Artifact.ID)
		if err != nil {
			return reply, err
		}
		// Auto-preparation can claim the sealed upload before the download worker
		// stores its final receipt. Both ready and claimed contain the same bytes.
		if a.Actor != actor || a.Serial != serial || a.Direction != "upload" ||
			(a.State != "ready" && a.State != "claimed") || a.SHA256 != data.Artifact.SHA256 ||
			a.Name != data.Artifact.Name || a.Size != data.Artifact.Size || serial != data.Artifact.Serial ||
			(row.Outcome != "observed" && row.Outcome != "verified") {
			return reply, &QueueFailure{409, "image artifact does not match the download receipt"}
		}
		result = map[string]json.RawMessage{}
		if err := json.Unmarshal(req.Result, &result); err != nil {
			return reply, invalidImageDownload
		}
		if len(data.Preparation) > 0 {
			var sub struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			}
			if json.Unmarshal(data.Preparation, &sub) != nil || sub.Kind != "image-prepare" || !taskReceiptID.MatchString(sub.ID) {
				return reply, invalidImageDownload
			}
			var related int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM tasks t JOIN task_targets s ON s.task_id=t.id
				WHERE t.id=? AND t.actor=? AND t.kind='image-prepare' AND s.serial=? AND s.connection_id=?`,
				sub.ID, actor, serial, "image-prepare:"+a.ID).Scan(&related)
			if err != nil {
				return reply, err
			}
		}
	}
	if req.Event != "update" {
		plan, err := decide(row)
		if err != nil {
			return reply, err
		}
		state, row.Outcome = plan.State, plan.Outcome
	}
	outcome, _ := json.Marshal(row.Outcome)
	result["_task_outcome"] = outcome
	encoded, err := json.Marshal(result)
	if err != nil {
		return reply, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET state=?,result=?,error=?,updated=? WHERE id=?",
		state, string(encoded), req.Error, now, req.TaskID)
	changed = true
	return reply, err
}

func imageDownloadJournal(ctx context.Context, conn *sql.Conn, req imageDownloadRequest) (imageDownloadReply, error) {
	reply := imageDownloadReply{}
	if req.Action == "transition" {
		if !taskReceiptID.MatchString(req.TaskID) || len(req.Error) > 2048 ||
			(req.Event != "fail" && (req.Error != "" || req.Cancelled || req.Entered)) ||
			(req.Event != "update" && req.Event != "complete" && req.Event != "fail") ||
			(req.Event != "update" && (len(req.Progress) > 0 || req.Outcome != "")) ||
			(req.Event == "fail" && len(req.Result) > 0) ||
			(len(req.Progress) > 0 && (len(req.Result) > 0 || req.Outcome != "")) {
			return reply, invalidImageDownload
		}
		return desktopTransaction(ctx, conn, func(tx *sql.Tx) (imageDownloadReply, error) { return imageJournalTransition(ctx, tx, req) })
	}
	if req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 || (req.Serial != nil && len(*req.Serial) > 100) {
		return reply, invalidImageDownload
	}
	if req.Action == "library" {
		return imageLibraryRows(ctx, conn, req)
	}
	if req.Action == "matches" || req.Action == "bind" {
		if len(req.Digests) < 1 || len(req.Digests) > 100 {
			return reply, invalidImageDownload
		}
		for _, digest := range req.Digests {
			if !desktopDigest.MatchString(digest) {
				return reply, invalidImageDownload
			}
		}
		if req.Action == "matches" {
			return downloadMatchList(ctx, conn, req)
		}
	}
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return reply, invalidImageDownload
	}
	switch req.Action {
	case "accept":
		if req.Serial == nil || req.Active < 0 || req.Limit < 1 || len(req.ClientID) > 80 {
			return reply, invalidImageDownload
		}
	case "bind":
		if !taskReceiptID.MatchString(req.TaskID) || req.Digests[0] != req.InputDigest {
			return reply, invalidImageDownload
		}
	case "request":
	default:
		return reply, invalidImageDownload
	}
	return desktopTransaction(ctx, conn, func(tx *sql.Tx) (imageDownloadReply, error) {
		switch req.Action {
		case "accept":
			return hostedImageTask(ctx, tx, req, *req.Serial, imageDownloadKind, imageDownloadTarget)
		case "bind":
			return bindImageDownload(ctx, tx, req)
		}
		saved, kind, err := imageAdmission(ctx, tx, req)
		if err != nil || saved.ExistingID == "" {
			return reply, err
		}
		if kind != imageDownloadKind || subtle.ConstantTimeCompare([]byte(saved.ExistingDigest), []byte(req.InputDigest)) != 1 {
			return reply, imageRequestConflict
		}
		return imageDownloadReply{TaskID: &saved.ExistingID, Replayed: true}, nil
	})
}
