package stationtask

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var shellCaseID = regexp.MustCompile(`^shell-[0-9a-f]{24}$`)

// The ID namespace makes a PC script unselectable by the board and port
// executors, including older versions after a downgrade.
var pcCaseID = regexp.MustCompile(`^pc-[0-9a-f]{24}$`)

var mixedCaseID = regexp.MustCompile(`^mixed-[0-9a-f]{24}$`)

type boardCaseLibraryRequest struct {
	Steps        json.RawMessage       `json:"steps,omitempty"`
	Target       string                `json:"target,omitempty"`
	Prerequisite string                `json:"prerequisite,omitempty"`
	StepPairs    []map[string]string   `json:"step_pairs,omitempty"`
	Action       string                `json:"action"`
	ID           *string               `json:"id"`
	Revision     *int64                `json:"revision"`
	Name         *string               `json:"name"`
	Script       *string               `json:"script"`
	Timeout      *int                  `json:"timeout"`
	Commands     *[]map[string]*string `json:"commands"`
}

type shellBoardCase struct {
	Prerequisite string              `json:"prerequisite,omitempty"`
	StepPairs    []map[string]string `json:"step_pairs,omitempty"`
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Script       string              `json:"script"`
	Timeout      int                 `json:"timeout"`
	Revision     int64               `json:"revision"`
	Commands     json.RawMessage     `json:"commands"`
}

type shellCaseVersion struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

type boardCaseLibraryReply struct {
	Cases    *[]shellBoardCase `json:"cases,omitempty"`
	Case     *shellBoardCase   `json:"case,omitempty"`
	Deleted  *shellCaseVersion `json:"deleted,omitempty"`
	Mutation bool              `json:"-"`
}

const shellCaseColumns = "id,name,script,timeout,revision,commands"

const readCaseColumns = "SELECT c.id,c.name,c.script,c.timeout,c.revision,c.commands,coalesce(d.prerequisite,''),coalesce(d.steps,'[]') FROM board_test_cases c LEFT JOIN board_case_definitions d ON c.id=d.case_id AND c.revision=d.revision "

// Qualify the revision in the join. Writes still use the original columns.
func (item *shellBoardCase) scan(row interface{ Scan(...any) error }) error {
	var commands, pairs string
	if err := row.Scan(&item.ID, &item.Name, &item.Script, &item.Timeout, &item.Revision, &commands, &item.Prerequisite, &pairs); err != nil {
		return err
	}
	document := bytes.TrimSpace([]byte(commands))
	if json.Unmarshal([]byte(pairs), &item.StepPairs) != nil || !validDescription(item.Prerequisite, item.StepPairs) || len(document) == 0 || document[0] != '[' || !json.Valid(document) {
		return &QueueFailure{503, "读取用例库失败"}
	}
	item.Commands = document
	return nil
}

func listShellBoardCases(ctx context.Context, conn *sql.Conn) (boardCaseLibraryReply, error) {
	rows, err := conn.QueryContext(ctx, readCaseColumns+"ORDER BY c.name,c.id")
	if err != nil {
		return boardCaseLibraryReply{}, err
	}
	defer rows.Close()
	cases := []shellBoardCase{}
	size := 0
	for rows.Next() {
		var item shellBoardCase
		if err := item.scan(rows); err != nil {
			return boardCaseLibraryReply{}, err
		}
		for _, step := range item.StepPairs {
			size += len(step["command"]) + len(step["expected"])
		}
		size += len(item.Prerequisite) + len(item.ID) + len(item.Name) + len(item.Script) + len(item.Commands)
		if size > MaxReceiptBytes {
			return boardCaseLibraryReply{}, &QueueFailure{413, "用例库过大"}
		}
		cases = append(cases, item)
	}
	return boardCaseLibraryReply{Cases: &cases}, rows.Err()
}

func shellCaseRevision(req boardCaseLibraryRequest) bool {
	return req.ID != nil && (shellCaseID.MatchString(*req.ID) || pcCaseID.MatchString(*req.ID) || mixedCaseID.MatchString(*req.ID)) && req.Revision != nil && *req.Revision > 0
}

func checkedShellCaseScript(value string) bool {
	return len(value) <= 8192 && strings.TrimSpace(value) != "" && !strings.ContainsFunc(value, func(ch rune) bool {
		return ch < 32 && ch != '\n' && ch != '\t'
	})
}

func checkedShellCaseCommands(steps []map[string]*string) bool {
	if len(steps) > 16 {
		return false
	}
	size := 0
	for _, step := range steps {
		expected, command := step["expected"], step["command"]
		if len(step) != 2 || expected == nil || command == nil || !checkedShellCaseScript(*command) || len(*expected) > 256 ||
			strings.ContainsFunc(*expected, func(ch rune) bool { return ch < 32 && ch != '\t' }) {
			return false
		}
		size += len(*command) + len(*expected)
	}
	return size <= 8192
}

func validDescription(pre string, pairs []map[string]string) bool {
	if len(pairs) > 16 || utf8.RuneCountInString(pre) > 500 || strings.ContainsAny(pre, "\x00\r") {
		return false
	}
	size := 0
	for _, p := range pairs {
		if len(p) != 2 || strings.TrimSpace(p["command"]) == "" || strings.TrimSpace(p["expected"]) == "" || strings.ContainsAny(p["command"]+p["expected"], "\x00\r") {
			return false
		}
		size += len(p["command"]) + len(p["expected"])
	}
	return size <= 8192
}

func saveShellBoardCase(ctx context.Context, conn *sql.Tx, req boardCaseLibraryRequest) (boardCaseLibraryReply, error) {
	create := req.ID == nil && req.Revision == nil
	if !create && (!shellCaseRevision(req) || *req.Revision == math.MaxInt64) {
		return boardCaseLibraryReply{}, &QueueFailure{400, "请选择要编辑的 Shell 用例"}
	}
	pc, mixed := req.Target == "pc", req.Target == "mixed"
	if mixed {
		// The mixed namespace stores only an ordered JSON array of references.
		// No shell or port executor can look it up as an executable script.
		var steps []map[string]any
		if req.Timeout != nil || req.Script != nil || req.Commands != nil || req.Prerequisite != "" || req.StepPairs != nil || len(req.Steps) > 24<<10 || json.Unmarshal(req.Steps, &steps) != nil || len(steps) < 2 || len(steps) > 32 {
			return boardCaseLibraryReply{}, &QueueFailure{400, "混合用例步骤无效"}
		}
		empty, unused := "", 1
		req.Script, req.Timeout, req.Commands = &empty, &unused, &[]map[string]*string{}
	}
	if !create && (pc != pcCaseID.MatchString(*req.ID) || mixed != mixedCaseID.MatchString(*req.ID)) || !pc && !mixed && req.Target != "" && req.Target != "board" ||
		!mixed && req.Steps != nil ||
		!validDescription(req.Prerequisite, req.StepPairs) || pc && (req.Script == nil || *req.Script == "") ||
		req.Name == nil || req.Script == nil || req.Timeout == nil || req.Commands == nil ||
		*req.Name == "" || strings.TrimSpace(*req.Name) != *req.Name || utf8.RuneCountInString(*req.Name) > 80 ||
		strings.ContainsFunc(*req.Name, func(ch rune) bool { return !unicode.IsPrint(ch) }) ||
		*req.Timeout < 1 || *req.Timeout > 180 || !checkedShellCaseCommands(*req.Commands) ||
		(!mixed && len(*req.Commands) == 0 && !checkedShellCaseScript(*req.Script)) ||
		(len(*req.Commands) != 0 && *req.Script != "") {
		return boardCaseLibraryReply{}, &QueueFailure{400, "无法识别用例字段"}
	}
	document, err := json.Marshal(*req.Commands)
	if err != nil {
		return boardCaseLibraryReply{}, err
	}
	if mixed {
		document = req.Steps
	}
	item := &shellBoardCase{Prerequisite: req.Prerequisite, StepPairs: req.StepPairs, Name: *req.Name, Script: *req.Script, Timeout: *req.Timeout, Commands: document}
	if create {
		var token [12]byte
		rand.Read(token[:])
		prefix := "shell-"
		if pc {
			prefix = "pc-"
		} else if mixed {
			prefix = "mixed-"
		}
		item.ID, item.Revision = prefix+hex.EncodeToString(token[:]), 1
		_, err = conn.ExecContext(ctx,
			"INSERT INTO board_test_cases ("+shellCaseColumns+") VALUES (?,?,?,?,?,?)",
			item.ID, item.Name, item.Script, item.Timeout, item.Revision, string(document))
	} else {
		item.ID, item.Revision = *req.ID, *req.Revision+1
		var result sql.Result
		result, err = conn.ExecContext(ctx,
			"UPDATE board_test_cases SET name=?,script=?,timeout=?,commands=?,revision=revision+1 WHERE id=? AND revision=?",
			item.Name, item.Script, item.Timeout, string(document), item.ID, *req.Revision)
		if err == nil {
			var changed int64
			changed, err = result.RowsAffected()
			if err == nil && changed != 1 {
				return boardCaseLibraryReply{}, &QueueFailure{409, "用例已更新，请重新打开后编辑"}
			}
		}
	}
	if err != nil {
		return boardCaseLibraryReply{}, err
	}
	if len(item.StepPairs) != 0 || item.Prerequisite != "" {
		steps, e := json.Marshal(item.StepPairs)
		if e != nil {
			return boardCaseLibraryReply{}, e
		}
		_, err = conn.ExecContext(ctx, `INSERT OR REPLACE INTO board_case_definitions(case_id,revision,prerequisite,steps) VALUES (?,?,?,?)`, item.ID, item.Revision, item.Prerequisite, string(steps))
	} else if !create {
		_, err = conn.ExecContext(ctx, `DELETE FROM board_case_definitions WHERE case_id=?`, item.ID)
	}
	return boardCaseLibraryReply{Case: item, Mutation: err == nil}, err
}

func deleteShellBoardCase(ctx context.Context, conn *sql.Conn, version shellCaseVersion) (boardCaseLibraryReply, error) {
	result, err := conn.ExecContext(ctx, "DELETE FROM board_test_cases WHERE id=? AND revision=?", version.ID, version.Revision)
	if err != nil {
		return boardCaseLibraryReply{}, err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return boardCaseLibraryReply{}, err
	}
	if deleted != 1 {
		return boardCaseLibraryReply{}, &QueueFailure{409, "用例已更新或移除，请刷新用例库"}
	}
	return boardCaseLibraryReply{Deleted: &version, Mutation: true}, nil
}

func handleBoardCaseLibrary(ctx context.Context, conn *sql.Conn, req boardCaseLibraryRequest) (boardCaseLibraryReply, error) {
	if req.Action == "save" {
		return boardTransaction(ctx, conn, func(tx *sql.Tx) (boardCaseLibraryReply, error) { return saveShellBoardCase(ctx, tx, req) })
	}
	if req.Steps == nil && req.Name == nil && req.Script == nil && req.Timeout == nil && req.Commands == nil && req.Target == "" && req.Prerequisite == "" && req.StepPairs == nil {
		switch {
		case req.Action == "list" && req.ID == nil && req.Revision == nil:
			return listShellBoardCases(ctx, conn)
		case req.Action == "delete" && shellCaseRevision(req):
			return deleteShellBoardCase(ctx, conn, shellCaseVersion{ID: *req.ID, Revision: *req.Revision})
		case req.Action == "lookup" && shellCaseRevision(req) && !mixedCaseID.MatchString(*req.ID):
			var item shellBoardCase
			err := item.scan(conn.QueryRowContext(ctx,
				readCaseColumns+"WHERE c.id=? AND c.revision=?", *req.ID, *req.Revision))
			if errors.Is(err, sql.ErrNoRows) {
				return boardCaseLibraryReply{}, &QueueFailure{409, "用例已更新，重新选择后再运行"}
			}
			return boardCaseLibraryReply{Case: &item}, err
		}
	}
	return boardCaseLibraryReply{}, &QueueFailure{400, "无法识别用例字段"}
}
