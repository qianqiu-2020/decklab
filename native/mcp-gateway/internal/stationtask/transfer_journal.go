package stationtask

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

func transferTaskKind(kind string) bool {
	return kind == "file-upload" || kind == "file-download" || kind == "file-copy"
}

type transferTarget struct {
	Serial       string `json:"serial"`
	ConnectionID string `json:"connection_id"`
}

type transferAdmission struct {
	Kind        string           `json:"kind"`
	Actor       string           `json:"actor"`
	ClientID    string           `json:"client_id"`
	Targets     []transferTarget `json:"targets"`
	Channels    []string         `json:"channels,omitempty"`
	Proof       *boardLeaseProof `json:"proof,omitempty"`
	RequestID   *string          `json:"request_id"`
	InputDigest *string          `json:"input_digest"`
	Active      int              `json:"active"`
	Limit       int              `json:"limit"`
	Closing     bool             `json:"closing"`
}

type transferTransition struct {
	desktopTransition
	Progress       json.RawMessage  `json:"progress"`
	Proof          *boardLeaseProof `json:"proof,omitempty"`
	CleanupUnknown bool             `json:"cleanup_unknown,omitempty"`
}

// The same legacy journal side table holds transfer and other board dispatch
// bindings. Store the ID and generation, never the lease credential.
type transferLeaseBinding struct {
	Channels   map[string]string `json:"target_channels,omitempty"`
	ID         string            `json:"board_lease_id"`
	Generation int64             `json:"board_lease_generation"`
}

var errTransferAdmission = &QueueFailure{400, "invalid file transfer task"}
var errTransferTransition = &QueueFailure{400, "invalid file transfer task transition"}
var errTransferArtifact = &QueueFailure{409, "下载产物缺失或与传输回执不匹配"}

func checkTransferTargets(ctx context.Context, tx *sql.Tx, targets []transferTarget, channels map[string]string,
	actor, client string, proof *boardLeaseProof, now float64) error {
	for _, target := range targets {
		if target.Serial == "" {
			// An unidentified UART may transfer files using its live capture
			// generation. It must remain unbound at dispatch.
			if err := checkPortLink(ctx, tx, target.ConnectionID, "serial"); err != nil {
				return err
			}
			var bound bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM connection_identities WHERE connection_id=?)",
				target.ConnectionID).Scan(&bound)
			if err != nil {
				return err
			}
			if bound {
				return &QueueFailure{409, "board connection identity changed"}
			}
			continue
		}
		if err := boardValidateTarget(ctx, tx, target.Serial, target.ConnectionID); err != nil {
			return err
		}
		if err := checkLinkPaths(ctx, tx, target.Serial, transferPaths(channels[target.Serial])...); err != nil {
			return err
		}
		if err := checkBoardHolds(ctx, tx, target.Serial); err != nil {
			return err
		}
		if err := checkControlLease(ctx, tx, target.Serial, actor, client, proof, now); err != nil {
			return err
		}
	}
	return nil
}

func acceptTransfer(ctx context.Context, conn *sql.Conn, req transferAdmission) (desktopAdmissionResult, error) {
	want := 1
	if req.Kind == "file-copy" {
		want = 2
	}
	if !transferTaskKind(req.Kind) || req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 ||
		(req.ClientID != "" && (!desktopToken.MatchString(req.ClientID) || len(req.ClientID) > 80)) ||
		len(req.Targets) != want || req.Active < 0 || req.Limit < 1 ||
		(req.RequestID == nil) != (req.InputDigest == nil) {
		return desktopAdmissionResult{}, errTransferAdmission
	}
	for _, target := range req.Targets {
		if len(target.Serial) > 100 || !validConnection(&target.ConnectionID) {
			return desktopAdmissionResult{}, errTransferAdmission
		}
	}
	if want == 2 && ((req.Targets[0].Serial != "" && req.Targets[0].Serial == req.Targets[1].Serial) ||
		req.Targets[0].ConnectionID == req.Targets[1].ConnectionID) {
		return desktopAdmissionResult{}, errTransferAdmission
	}
	if req.Proof != nil && !validBoardLeaseProof(req.Proof) {
		return desktopAdmissionResult{}, &QueueFailure{423, "current execution lease is required"}
	}
	return boardTransaction(ctx, conn, func(tx *sql.Tx) (reply desktopAdmissionResult, err error) {
		snapshot := admissionSnapshot{Active: req.Active, Limit: req.Limit, Closing: req.Closing}
		var savedKind string
		if req.RequestID != nil {
			if !requestIDPattern.MatchString(*req.RequestID) || !desktopDigest.MatchString(*req.InputDigest) {
				return reply, errTransferAdmission
			}
			snapshot.SubmittedDigest = *req.InputDigest
			err = tx.QueryRowContext(ctx, boardSavedRequest, req.Actor, *req.RequestID).
				Scan(&snapshot.ExistingID, &snapshot.ExistingDigest, &savedKind)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return reply, err
			}
		}
		plan, err := admit(snapshot)
		if err != nil {
			return reply, err
		}
		switch plan.Action {
		case "replay":
			if savedKind == req.Kind {
				return desktopAdmissionResult{TaskID: plan.TaskID, Replayed: true}, nil
			}
			return reply, boardRequestConflict()
		case "conflict":
			return reply, boardRequestConflict()
		case "stopping":
			return reply, &QueueFailure{503, "collector is stopping"}
		case "busy":
			return reply, &QueueFailure{429, "too many active tasks"}
		}
		client := req.ClientID
		if req.Actor != "web" {
			client = ""
		}
		now := desktopJournalTime()
		var binding transferLeaseBinding
		if len(req.Channels) != 0 {
			if len(req.Channels) != len(req.Targets) {
				return reply, errTransferAdmission
			}
			binding.Channels = make(map[string]string)
			for i, channel := range req.Channels {
				serial := req.Targets[i].Serial
				if channel != "serial" && (serial == "" || channel != "adb" && channel != "ssh") {
					return reply, errTransferAdmission
				}
				// Bound endpoints must have distinct serials. Unbound UARTs
				// can only transfer via serial, even on a two-port copy.
				binding.Channels[serial] = channel
			}
		}
		if err := checkTransferTargets(ctx, tx, req.Targets, binding.Channels, req.Actor, client, req.Proof, now); err != nil {
			return reply, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
			VALUES (?,?,?,?,'queued','{}','{"_task_outcome":"not-issued"}','',?,?,0)`,
			plan.TaskID, req.Kind, req.Actor, client, now, now); err != nil {
			return reply, err
		}
		if req.Proof != nil {
			binding.ID, binding.Generation = req.Proof.ID, req.Proof.Generation
		}
		if req.Proof != nil || len(binding.Channels) > 0 {
			document, err := json.Marshal(binding)
			if err != nil {
				return reply, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO flash_details(task_id,document,next_event) VALUES(?,?,0)`,
				plan.TaskID, string(document)); err != nil {
				return reply, err
			}
		}
		for _, target := range req.Targets {
			if _, err := tx.ExecContext(ctx, "INSERT INTO task_targets (task_id,serial,connection_id) VALUES (?,?,?)",
				plan.TaskID, target.Serial, target.ConnectionID); err != nil {
				return reply, err
			}
		}
		if req.RequestID != nil {
			if _, err := tx.ExecContext(ctx, "INSERT INTO flash_requests (actor,request_id,input_digest,task_id) VALUES (?,?,?,?)",
				req.Actor, *req.RequestID, *req.InputDigest, plan.TaskID); err != nil {
				return reply, err
			}
		}
		return desktopAdmissionResult{TaskID: plan.TaskID}, nil
	})
}

func matchTransferRequest(ctx context.Context, conn *sql.Conn, req boardRequestMatch) (*string, error) {
	if req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 ||
		!requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, errTransferAdmission
	}
	var id, digest, kind string
	err := conn.QueryRowContext(ctx, boardSavedRequest, req.Actor, req.RequestID).Scan(&id, &digest, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !transferTaskKind(kind) || subtle.ConstantTimeCompare([]byte(digest), []byte(req.InputDigest)) != 1 {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func transferTargets(ctx context.Context, tx *sql.Tx, taskID string) ([]transferTarget, error) {
	rows, err := tx.QueryContext(ctx, "SELECT serial,connection_id FROM task_targets WHERE task_id=?", taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []transferTarget
	for rows.Next() {
		var target transferTarget
		if err := rows.Scan(&target.Serial, &target.ConnectionID); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

func changeTransfer(ctx context.Context, conn *sql.Conn, req transferTransition) (bool, error) {
	if !taskReceiptID.MatchString(req.TaskID) || len(req.Error) > 2048 ||
		(req.Event != "issue" && req.Proof != nil) ||
		(req.Event != "fail" && (req.Error != "" || req.Cancelled || req.Entered || req.CleanupUnknown)) ||
		(req.Event != "complete" && req.Result != nil) || (req.Event != "update" && (req.Progress != nil || req.Outcome != "")) ||
		(req.Event == "update" && !(req.Outcome == "verified" && req.Progress == nil || req.Outcome == "" && req.Progress != nil)) {
		return false, errTransferTransition
	}
	return boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		row := request{Event: req.Event, Cancelled: req.Cancelled, Entered: req.Entered}
		var saved, lease sql.NullString
		var actor, client string
		var cancelled bool
		err := tx.QueryRowContext(ctx, `SELECT t.kind,t.state,t.actor,t.client_id,t.result,t.cancel_requested,d.document
			FROM tasks t LEFT JOIN flash_details d ON d.task_id=t.id WHERE t.id=?`, req.TaskID).
			Scan(&row.Kind, &row.State, &actor, &client, &saved, &cancelled, &lease)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !transferTaskKind(row.Kind) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		result, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		row.Outcome = journalOutcome(result)
		state, outcome := row.State, row.Outcome
		if (state != "queued" && state != "running") && req.Event != "issue" {
			return false, nil
		}
		switch req.Event {
		case "issue":
			action := planIssue(issueSnapshot{State: state, CancelRequested: cancelled})
			if action == "cancelled" {
				return false, &QueueFailure{409, "task cancelled"}
			}
			if action != "issue" || outcome != "not-issued" {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			targets, err := transferTargets(ctx, tx, req.TaskID)
			if err != nil {
				return false, err
			}
			if len(targets) == 0 {
				return false, &QueueFailure{409, "board connection identity changed"}
			}
			var original transferLeaseBinding
			if lease.Valid && json.Unmarshal([]byte(lease.String), &original) != nil {
				return false, deniedBoardLease("stale-lease")
			}
			if original.ID != "" || original.Generation != 0 || req.Proof != nil {
				if !validBoardLeaseProof(req.Proof) || original.ID != req.Proof.ID || original.Generation != req.Proof.Generation {
					return false, deniedBoardLease("stale-lease")
				}
			} else if lease.Valid && len(original.Channels) == 0 {
				return false, deniedBoardLease("stale-lease")
			}
			if err := checkTransferTargets(ctx, tx, targets, original.Channels, actor, client, req.Proof, desktopJournalTime()); err != nil {
				return false, err
			}
			outcome = "issued"
		case "update", "complete":
			if state != "running" || (outcome != "issued" && outcome != "verified") {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			targets, err := transferTargets(ctx, tx, req.TaskID)
			if err != nil {
				return false, err
			}
			if req.Event == "complete" {
				receipt := decodeTransferResult(req.Result, row.Kind, targets)
				if receipt == nil {
					return false, errTransferTransition
				}
				if row.Kind == "file-upload" && receipt.Overwrite != nil {
					var original transferLeaseBinding
					if !lease.Valid || json.Unmarshal([]byte(lease.String), &original) != nil ||
						original.ID != receipt.ReservationID || original.Generation != receipt.LeaseGeneration {
						return false, errTransferTransition
					}
					input, e := readArtifact(ctx, tx, receipt.ArtifactID)
					if e != nil || input == nil || input.Actor != actor || input.TaskID == nil || *input.TaskID != req.TaskID ||
						input.Direction != "upload" || input.State != "consumed" || input.Serial != receipt.Transfer.Destination.Serial ||
						input.Size != *receipt.Size || input.Received != input.Size || input.SHA256 != receipt.SHA256 || input.Name != receipt.Transfer.Source.Name {
						return false, errTransferArtifact
					}
				}
				if row.Kind == "file-download" {
					source := receipt.Transfer.Source
					var matches bool
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM transfer_artifacts
						WHERE id=? AND task_id=? AND actor=? AND direction='download' AND state='available'
						AND serial=coalesce((SELECT serial FROM connection_identities WHERE connection_id=?),?)
						AND name=? AND size=? AND received=size AND sha256=?)`, receipt.ArtifactID, req.TaskID, actor,
						source.ConnectionID, source.Serial, receipt.Name, *receipt.Size, receipt.SHA256).Scan(&matches); err != nil {
						return false, err
					}
					if !matches {
						return false, errTransferArtifact
					}
				}
				result, err = readJournalResult(sql.NullString{String: string(req.Result), Valid: true})
				if err != nil {
					return false, err
				}
				state, outcome = "completed", "verified"
			} else if req.Progress != nil {
				if !validateTransferProgress(req.Progress, row.Kind, targets) {
					return false, errTransferTransition
				}
			} else {
				// Acknowledge the marker sent by older collectors. Only the
				// final receipt can publish a verified result.
				return true, nil
			}
		case "fail":
			if req.CleanupUnknown {
				// A stopped worker does not prove the peer removed its
				// staging files. Keep this distinct from cancel_requested.
				result["cleanup_confirmed"] = json.RawMessage("false")
			}
			plan, err := decide(row)
			if err != nil {
				return false, err
			}
			state, outcome = plan.State, plan.Outcome
		default:
			return false, errTransferTransition
		}
		result["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		encoded, err := json.Marshal(result)
		if err != nil {
			return false, err
		}
		var progress *string
		if req.Progress != nil {
			value := string(req.Progress)
			progress = &value
		}
		changed, err := tx.ExecContext(ctx, `
			UPDATE tasks SET state=?,result=?,progress=coalesce(?,progress),updated=?,error=CASE WHEN ?='fail' THEN ? ELSE error END
			WHERE id=? AND state=? AND result IS ? AND cancel_requested=?`,
			state, string(encoded), progress, desktopJournalTime(), req.Event, transferRecordedError(req.Error, req.Cancelled),
			req.TaskID, row.State, saved, cancelled)
		if err != nil {
			return false, err
		}
		count, err := changed.RowsAffected()
		if err != nil {
			return false, err
		}
		if count != 1 {
			return false, errors.New("transfer task changed during its write transaction")
		}
		return true, nil
	})
}

// Transfer output may contain board data. Only fixed diagnostics, never a
// prefix followed by arbitrary output, can be copied into a task receipt.
func transferRecordedError(message string, cancelled bool) string {
	switch message {
	case "worker could not start", "device connection or identity changed", "peer transfer failed",
		"execution lease is stale", "execution lease requires recovery", "current execution lease is required",
		"board execution is owned by another client", "board operation or recovery hold is active",
		"upload offset mismatch", "download offset mismatch", "upload checksum mismatch",
		"staged upload size changed", "staged upload checksum changed", "source checksum changed",
		"source transfer offset mismatch", "destination transfer offset mismatch", "destination SHA-256 mismatch",
		"source file changed during transfer", "文件传输 I/O 失败", "下载产物缺失或与传输回执不匹配", "artifact is owned by an active task",
		"artifact not found", "artifact quota exceeded", "insufficient free space for artifact",
		"板端缺少可用的 wc -c，无法核对文件大小", "板端需要 mkdir、rm 和 rmdir 管理临时文件",
		"板端缺少 ln，无法保证不覆盖已有文件", "板端缺少 mv，无法替换目标文件",
		"板端不支持 base64 -d 或 printf %b，无法解码串口数据",
		"板端无法回读文件，请提供 base64、od、hexdump 或支持逐字节读取的 ash",
		"串口传输工具检测回执不完整", "板端文件回读失败，请核对文件和串口连接",
		"板端暂存文件回读校验失败，未发布目标文件", "板端文件不可读或无法核实校验值",
		"板端暂存文件或写入位置已变化，已停止传输", "板端写入结果不确定，校验未通过",
		"无法准备板端上传目录：目标已存在 (exists)", "无法准备板端上传目录：无法创建暂存文件 (create)",
		"板端校验或落盘失败：暂存文件不可用 (stage)", "板端校验或落盘失败：目标已存在 (exists)",
		"板端校验或落盘失败：无法发布目标文件 (promote)", "板端校验或落盘失败：内容校验失败 (checksum)",
		"板端校验或落盘失败：未确认", "板端文件在传输期间发生变化", "传输内容的 SHA-256 校验失败",
		"板端返回的分块损坏", "板端返回的 gzip 分块损坏", "板端文件已变化，分块长度不匹配",
		"serial transfer acknowledgement timed out", "incomplete serial frame", "serial delivery unconfirmed",
		"原 USB 调试连接不可用，未执行文件操作", "原板卡连接已变化，未执行文件操作",
		"板卡或启动编号已变化，未执行文件操作", "无法经本板串口核实 SSH 主机身份和启动编号",
		SSHKeyLoginDenied, SSHKeyStorageError, "请先在本板的 SSH 设置保存登录信息", "本板 SSH 登录信息无效", "本板暂无可用的 SSH 地址",
		"未读到与本板身份匹配的 SSH 主机公钥", "无法建立经主机公钥验证的 SSH 连接",
		"本板 SSH 连接或认证失败，请核对 SSH 设置与服务状态",
		"板卡拒绝了 DeckLab 已保存的 SSH 账号，请在本板的 SSH 设置中重新连接并保存",
		"板卡拒绝了本次 SSH 登录，请检查账号及 sshd 的登录策略":
		return message
	}
	if cancelled {
		return "task cancelled"
	}
	return "file transfer failed"
}

func recordTransferActivity(ctx context.Context, conn *sql.Conn, event desktopActivity) (bool, error) {
	if event.Serial == "" || len(event.Serial) > 100 || event.Actor == "" || utf8.RuneCountInString(event.Actor) > 80 ||
		len(event.Detail) > 2048 || strings.ContainsAny(event.Detail, "\r\n\x00") ||
		!slices.Contains([]string{"file-transfer-start", "file-transfer-finish", "file-transfer-abort"}, event.Action) {
		return false, errTransferAdmission
	}
	return recordTaskActivity(ctx, conn, event)
}

// SSH login fields remain private to the existing collector-worker channel.
type boardSSHLogin struct {
	User     string `json:"ssh_user"`
	Password string `json:"ssh_password"`
	Revision int    `json:"revision"`
}

func readBoardSSHLogin(ctx context.Context, conn *sql.Conn, serial string) (*boardSSHLogin, error) {
	if serial == "" || len(serial) > 100 {
		return nil, errTransferAdmission
	}
	var login boardSSHLogin
	err := conn.QueryRowContext(ctx, `SELECT ssh_user,ssh_password,revision FROM ssh_credentials WHERE serial=?
		AND NOT EXISTS (SELECT 1 FROM identity_conflicts WHERE serial=?)`, serial, serial).
		Scan(&login.User, &login.Password, &login.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &login, err
}
