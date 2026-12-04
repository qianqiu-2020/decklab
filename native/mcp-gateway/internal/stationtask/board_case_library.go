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

type boardCaseLibraryRequest struct {
	Action   string                `json:"action"`
	ID       *string               `json:"id"`
	Revision *int64                `json:"revision"`
	Name     *string               `json:"name"`
	Script   *string               `json:"script"`
	Timeout  *int                  `json:"timeout"`
	Commands *[]map[string]*string `json:"commands"`
}

type shellBoardCase struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Script   string          `json:"script"`
	Timeout  int             `json:"timeout"`
	Revision int64           `json:"revision"`
	Commands json.RawMessage `json:"commands"`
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

func (item *shellBoardCase) scan(row interface{ Scan(...any) error }) error {
	var commands string
	if err := row.Scan(&item.ID, &item.Name, &item.Script, &item.Timeout, &item.Revision, &commands); err != nil {
		return err
	}
	document := bytes.TrimSpace([]byte(commands))
	if len(document) == 0 || document[0] != '[' || !json.Valid(document) {
		return &QueueFailure{503, "读取用例库失败"}
	}
	item.Commands = document
	return nil
}

func listShellBoardCases(ctx context.Context, conn *sql.Conn) (boardCaseLibraryReply, error) {
	rows, err := conn.QueryContext(ctx, "SELECT "+shellCaseColumns+" FROM board_test_cases ORDER BY name,id")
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
		size += len(item.ID) + len(item.Name) + len(item.Script) + len(item.Commands)
		if size > MaxReceiptBytes {
			return boardCaseLibraryReply{}, &QueueFailure{413, "用例库过大"}
		}
		cases = append(cases, item)
	}
	return boardCaseLibraryReply{Cases: &cases}, rows.Err()
}

func shellCaseRevision(req boardCaseLibraryRequest) bool {
	return req.ID != nil && shellCaseID.MatchString(*req.ID) && req.Revision != nil && *req.Revision > 0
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

func saveShellBoardCase(ctx context.Context, conn *sql.Conn, req boardCaseLibraryRequest) (boardCaseLibraryReply, error) {
	create := req.ID == nil && req.Revision == nil
	if !create && (!shellCaseRevision(req) || *req.Revision == math.MaxInt64) {
		return boardCaseLibraryReply{}, &QueueFailure{400, "请选择要编辑的 Shell 用例"}
	}
	if req.Name == nil || req.Script == nil || req.Timeout == nil || req.Commands == nil ||
		*req.Name == "" || strings.TrimSpace(*req.Name) != *req.Name || utf8.RuneCountInString(*req.Name) > 80 ||
		strings.ContainsFunc(*req.Name, func(ch rune) bool { return !unicode.IsPrint(ch) }) ||
		*req.Timeout < 1 || *req.Timeout > 180 || !checkedShellCaseCommands(*req.Commands) ||
		(len(*req.Commands) == 0 && !checkedShellCaseScript(*req.Script)) ||
		(len(*req.Commands) != 0 && *req.Script != "") {
		return boardCaseLibraryReply{}, &QueueFailure{400, "无法识别用例字段"}
	}
	document, err := json.Marshal(*req.Commands)
	if err != nil {
		return boardCaseLibraryReply{}, err
	}
	item := &shellBoardCase{Name: *req.Name, Script: *req.Script, Timeout: *req.Timeout, Commands: document}
	if create {
		var token [12]byte
		rand.Read(token[:])
		item.ID, item.Revision = "shell-"+hex.EncodeToString(token[:]), 1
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
		return saveShellBoardCase(ctx, conn, req)
	}
	if req.Name == nil && req.Script == nil && req.Timeout == nil && req.Commands == nil {
		switch {
		case req.Action == "list" && req.ID == nil && req.Revision == nil:
			return listShellBoardCases(ctx, conn)
		case req.Action == "delete" && shellCaseRevision(req):
			return deleteShellBoardCase(ctx, conn, shellCaseVersion{ID: *req.ID, Revision: *req.Revision})
		case req.Action == "lookup" && shellCaseRevision(req):
			var item shellBoardCase
			err := item.scan(conn.QueryRowContext(ctx,
				"SELECT "+shellCaseColumns+" FROM board_test_cases WHERE id=? AND revision=?", *req.ID, *req.Revision))
			if errors.Is(err, sql.ErrNoRows) {
				return boardCaseLibraryReply{}, &QueueFailure{409, "用例已更新，重新选择后再运行"}
			}
			return boardCaseLibraryReply{Case: &item}, err
		}
	}
	return boardCaseLibraryReply{}, &QueueFailure{400, "无法识别用例字段"}
}
