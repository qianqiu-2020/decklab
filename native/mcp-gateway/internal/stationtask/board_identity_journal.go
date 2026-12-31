package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ReopenedPort is supplied only by the collector after a brief interruption.
// The device number may change, but the registered USB path must not.
type ReopenedPort struct {
	Path, Device string
}

type boardIdentityRequest struct {
	Action             string                   `json:"action"`
	Actor              string                   `json:"actor,omitempty"`
	Serial             string                   `json:"serial"`
	Info               json.RawMessage          `json:"info"`
	Path               string                   `json:"path"`
	Device             string                   `json:"device"`
	Label              *string                  `json:"label"`
	ConnectionID       *string                  `json:"connection_id"`
	OldSerial          string                   `json:"old_serial"`
	ConflictResolution *boardConflictResolution `json:"conflict_resolution"`
	SourceEvent        string                   `json:"source_event"`
	ArchiveAlias       *boardArchiveAlias       `json:"archive_alias"`
	SlotTaskID         string                   `json:"slot_task_id"`
	IdentifyTaskID     string                   `json:"identify_task_id"`
	PortAlias          string                   `json:"port_alias,omitempty"`
	Pair               *slotPairEvidence        `json:"pair,omitempty"`
	reopened           *ReopenedPort            // local observation, never a request field
}

type boardConflictResolution struct {
	Serial     string  `json:"serial"`
	Actor      string  `json:"actor"`
	DetectedAt float64 `json:"detected_at"`
	Reason     string  `json:"reason"`
}

type boardIdentityReply struct {
	Board      *boardRegistryRecord `json:"board,omitempty"`
	Label      string               `json:"label,omitempty"`
	LastSeen   *float64             `json:"last_seen,omitempty"`
	DetectedAt *float64             `json:"detected_at,omitempty"`
	Changed    *bool                `json:"changed,omitempty"`
	// Pairing is the pending pair-only slot record that this binding closed.
	// It is present only when a serial-login identification bound the console
	// of a current pair-only record.
	Pairing *slotPairingReply `json:"pairing,omitempty"`
}

var boardRegistryLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
var observedBMCResource = regexp.MustCompile(`^bmc:[0-9a-f]{64}$`)

func validRegistryLabel(label string) bool {
	return boardRegistryLabel.MatchString(label) && !strings.HasPrefix(label, "pending-") &&
		!strings.HasPrefix(label, "unprovisioned-")
}

func validRegistrySerial(serial string) bool {
	return serial != "" && len(serial) <= 100 && !IsPortControlKey(serial) && strings.TrimSpace(serial) == serial &&
		!strings.ContainsFunc(serial, func(ch rune) bool { return ch < 32 })
}

func validIdentityPath(path string) bool {
	return len(path) <= 4096 && !strings.ContainsRune(path, 0)
}

func validIdentityConflictReason(reason string) bool {
	return strings.TrimSpace(reason) != "" && len(reason) <= 2048 &&
		!strings.ContainsFunc(reason, func(ch rune) bool { return ch < 32 || ch >= 127 && ch <= 159 })
}

func validateBoardIdentity(req boardIdentityRequest) error {
	if req.Actor != "" && (!boardGrantActor.MatchString(req.Actor) ||
		(req.Action != "rename" && req.Action != "set-log-alias")) {
		return &QueueFailure{403, "invalid board metadata actor"}
	}
	if req.PortAlias != "" && identityPortSource(req.Action) == "" {
		return &QueueFailure{400, "invalid port alias request"}
	}
	if !validPortAlias(req.PortAlias) {
		return &QueueFailure{400, "invalid port alias"}
	}
	if req.Action == "rename" || req.Action == "rename-attachment" {
		return validateBoardRename(req)
	}
	if req.Action == "pair-slot-control" {
		// Pair-only identification has no board serial yet. The request names
		// the slot task, the echoing UART and the USB target instead.
		if req.Serial != "" || req.Info != nil || req.Label != nil || req.OldSerial != "" ||
			req.ConflictResolution != nil || req.SourceEvent != "" || req.ArchiveAlias != nil ||
			req.IdentifyTaskID != "" || !taskReceiptID.MatchString(req.SlotTaskID) ||
			req.ConnectionID == nil || *req.ConnectionID == "" || !validIdentityPath(req.Path) ||
			req.Path == "" || !validIdentityPath(req.Device) || req.Pair == nil || !req.Pair.valid() {
			return &QueueFailure{400, "invalid slot pair request"}
		}
		return nil
	}
	if !validRegistrySerial(req.Serial) {
		if strings.ContainsFunc(req.Serial, func(ch rune) bool { return ch < 32 }) {
			return &QueueFailure{400, "序列号含控制字符"}
		}
		return &QueueFailure{400, "设备没有有效的唯一序列号（1–100 字节）"}
	}
	if !validIdentityPath(req.Path) || !validIdentityPath(req.Device) {
		return &QueueFailure{400, "invalid board attachment path"}
	}
	if req.ConnectionID != nil && (*req.ConnectionID == "" || utf8.RuneCountInString(*req.ConnectionID) > 80) {
		return &QueueFailure{400, "invalid connection identity"}
	}
	verified := req.Action == "record-identification" && req.SourceEvent == "slot-verified"
	if (req.SlotTaskID != "" || verified) && (req.Action != "bind-slot-control" && !verified ||
		!taskReceiptID.MatchString(req.SlotTaskID)) {
		return &QueueFailure{400, "invalid slot identification task"}
	}
	if req.IdentifyTaskID != "" && (req.Action != "bind-uart-identify" || !taskReceiptID.MatchString(req.IdentifyTaskID)) {
		return invalidUARTIdentify
	}
	switch req.Action {
	case "register-observed-bmc":
		var observation struct {
			Serial       string `json:"serial"`
			SerialSource string `json:"serial_source"`
			Status       string `json:"identity_status"`
			ManagementID string `json:"management_id"`
		}
		if len(req.Info) > 32768 || json.Unmarshal(req.Info, &observation) != nil ||
			observation.Serial != req.Serial || observation.SerialSource != "bmc" ||
			observation.Status != "provisional" || !observedBMCResource.MatchString(observation.ManagementID) ||
			req.Path != "" || req.Device != "" || req.Label != nil || req.ConnectionID != nil ||
			req.OldSerial != "" || req.SourceEvent != "" {
			return &QueueFailure{400, "invalid BMC observation identity"}
		}
	case "bind", "promote", "bind-slot-control", "bind-uart-identify":
		var identity struct {
			Serial string `json:"serial"`
		}
		if len(req.Info) > 32768 || json.Unmarshal(req.Info, &identity) != nil ||
			strings.TrimSpace(identity.Serial) != req.Serial {
			return &QueueFailure{400, "invalid board identity document"}
		}
		if req.Action == "promote" && (!validRegistrySerial(req.OldSerial) || req.OldSerial == req.Serial ||
			req.Label != nil || req.ConflictResolution != nil) {
			return &QueueFailure{400, "invalid board identity promotion"}
		}
		if req.Action == "bind-slot-control" && (req.SlotTaskID == "" || req.ConnectionID == nil ||
			req.Path == "" || req.Device == "" || req.OldSerial != "" || req.ConflictResolution != nil || req.Label != nil) {
			return &QueueFailure{400, "invalid slot identification task"}
		}
		if req.Action == "bind-uart-identify" && (req.IdentifyTaskID == "" || req.ConnectionID == nil ||
			req.Path == "" || req.Device == "" || req.Label != nil || req.OldSerial != "") {
			return invalidUARTIdentify
		}
	case "touch", "mark-conflict":
	case "attach-connection":
		if req.ConnectionID == nil || req.Label != nil || req.Info != nil || req.OldSerial != "" ||
			req.Path != "" || req.Device != "" || req.SourceEvent != "" {
			return &QueueFailure{400, "invalid connection identity"}
		}
	case "record-identification":
		if req.SourceEvent != "identified" && req.SourceEvent != "identified-usb-link" && !verified {
			return &QueueFailure{400, "invalid board identification event"}
		}
	case "record-adb-path":
	case "set-log-alias":
		if !validArchiveAlias(req.ArchiveAlias) {
			return &QueueFailure{400, "无效的日志别名"}
		}
	default:
		return &QueueFailure{400, "invalid board identity action"}
	}
	if req.ArchiveAlias != nil && req.Action != "set-log-alias" {
		return &QueueFailure{400, "无效的日志别名请求"}
	}
	if resolve := req.ConflictResolution; resolve != nil {
		if (req.Action != "bind" && req.Action != "bind-uart-identify") ||
			resolve.Serial != req.Serial || resolve.Actor != "web" || resolve.DetectedAt <= 0 {
			return &QueueFailure{400, "无效的档案关联确认"}
		}
		if !validIdentityConflictReason(resolve.Reason) {
			return &QueueFailure{400, "解除冲突须填写核实原因（1–2048 字节，不含控制字符）"}
		}
	}
	return nil
}

func validateBoardRename(req boardIdentityRequest) error {
	if req.Label == nil || !boardRegistryLabel.MatchString(*req.Label) {
		return &QueueFailure{400, "标签须为 1–64 位字母、数字、点、下划线或连字符，首位为字母或数字"}
	}
	if !validRegistryLabel(*req.Label) {
		return &QueueFailure{400, "pending- 和 unprovisioned- 前缀保留给待识别连接"}
	}
	if req.Device != "" || req.Info != nil || req.OldSerial != "" ||
		req.ConflictResolution != nil || req.SourceEvent != "" || req.ArchiveAlias != nil || req.SlotTaskID != "" || req.IdentifyTaskID != "" ||
		(req.ConnectionID != nil && (*req.ConnectionID == "" || utf8.RuneCountInString(*req.ConnectionID) > 80)) {
		return &QueueFailure{400, "invalid board label request"}
	}
	if req.Action == "rename-attachment" {
		if req.Serial != "" || req.Path == "" || len(req.Path) > 2048 || req.ConnectionID == nil ||
			strings.ContainsFunc(req.Path, func(ch rune) bool { return ch < 32 }) {
			return &QueueFailure{400, "当前串口没有有效的连接位置"}
		}
	} else if !validRegistrySerial(req.Serial) || req.Path != "" {
		return &QueueFailure{400, "请先识别设备序列号"}
	}
	return nil
}

func renameBoardRegistry(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) (*boardRegistryRecord, error) {
	if req.ConnectionID != nil {
		var identified bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM connection_identities WHERE connection_id=? AND serial=?)",
			*req.ConnectionID, req.Serial).Scan(&identified); err != nil {
			return nil, err
		}
		if !identified {
			return nil, &QueueFailure{409, "串口连接已变化，请刷新后修改标签"}
		}
	}
	old, err := readBoardRegistryRow(ctx, tx, req.Serial)
	if err != nil {
		return nil, err
	}
	if old == nil {
		return nil, &QueueFailure{404, "请先识别设备序列号"}
	}
	if old.Label == *req.Label {
		return old, nil
	}
	available, err := boardLabelAvailable(ctx, tx, req.Serial, *req.Label)
	if err != nil {
		return nil, err
	}
	if !available {
		return nil, &QueueFailure{409, "标签已被其他设备使用"}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE boards SET label=? WHERE serial=?", *req.Label, req.Serial); err != nil {
		return nil, err
	}
	detail, _ := json.Marshal(map[string]string{"previous": old.Label, "label": *req.Label})
	actor := req.Actor
	if actor == "" {
		actor = "web"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'board-label-changed',?)`, req.Serial, now, actor, string(detail)); err != nil {
		return nil, err
	}
	old.Label = *req.Label
	return old, nil
}

func renameRegistryAttachment(ctx context.Context, tx *sql.Tx, req boardIdentityRequest) error {
	var identified bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM connection_identities WHERE connection_id=?)",
		*req.ConnectionID).Scan(&identified); err != nil {
		return err
	}
	if identified {
		return &QueueFailure{409, "设备身份已变化，请刷新后修改标签"}
	}
	// The collector verifies the live device and its current plug generation
	// under its device lock. This persists only the annotation of that port.
	_, err := tx.ExecContext(ctx, `INSERT INTO attachment_labels(port,label) VALUES(?,?)
		ON CONFLICT(port) DO UPDATE SET label=excluded.label`, req.Path, *req.Label)
	return err
}

func readBoardRegistryRow(ctx context.Context, tx *sql.Tx, serial string) (*boardRegistryRecord, error) {
	var row boardRegistryRecord
	err := row.scan(tx.QueryRowContext(ctx, "SELECT "+directoryColumns+" FROM boards b WHERE b.serial=?", serial))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

const bindConnectionArtifactsSQL = `UPDATE transfer_artifacts SET serial=? WHERE serial='' AND task_id IN
	(SELECT task_id FROM task_targets WHERE connection_id=? GROUP BY task_id
	HAVING (SELECT COUNT(*) FROM task_targets t WHERE t.task_id=task_targets.task_id)=1)`

func bindBoardConnection(ctx context.Context, tx *sql.Tx, serial string, connectionID *string, now float64) error {
	if connectionID == nil {
		return nil
	}
	var retired bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events
		WHERE action='serial-attachment-retired' AND detail=?)`, *connectionID).Scan(&retired); err != nil {
		return err
	}
	if retired {
		return boardSwitchStale
	}
	var original string
	err := tx.QueryRowContext(ctx, `SELECT serial FROM connection_identities WHERE connection_id=?`,
		*connectionID).Scan(&original)
	if err == nil && original != serial {
		return &QueueFailure{409, "connection already belongs to another board; prepare a board switch first"}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if original == "" {
		// A probe response may race a new port-mode or UART attachment.
		// Never transfer an existing session to the replacement generation.
		if err := checkPortLink(ctx, tx, *connectionID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE link_leases SET state='recovery',updated=?
			WHERE state='active' AND serial=? AND connection_id<>'' AND connection_id<>?`, now, serial, *connectionID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO connection_identities(connection_id,serial,identified)
		VALUES(?,?,?) ON CONFLICT(connection_id) DO NOTHING`, *connectionID, serial, now); err != nil {
		return err
	}
	// Only the one target of a submitted task proves who owns an unbound
	// artifact. Unsubmitted data and transfers between boards stay untouched.
	_, err = tx.ExecContext(ctx, bindConnectionArtifactsSQL, serial, *connectionID)
	return err
}

func boardLabelAvailable(ctx context.Context, tx *sql.Tx, serial, label string) (bool, error) {
	var inUse bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards WHERE label=? AND serial<>?)`,
		label, serial).Scan(&inUse)
	return !inUse, err
}

func selectBoardRegistryLabel(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, old *boardRegistryRecord) (string, error) {
	var label string
	if old != nil && req.Label == nil {
		return old.Label, nil
	}
	if req.Label != nil && (*req.Label != "" || old != nil) {
		label = *req.Label
	} else {
		err := tx.QueryRowContext(ctx, `SELECT label FROM attachment_labels WHERE port=?`, req.Path).Scan(&label)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if label == "" {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(req.Info, &fields); err != nil {
				return "", err
			}
			if hostname := fields["hostname"]; hostname != nil && json.Unmarshal(hostname, &label) != nil {
				label = hashBoardRegistryLabel(req.Serial)
			}
		}
		if label == "" {
			// Escaping a non-label character in the original serial would put
			// '%' in the candidate. The existing rule then uses the hash.
			label = "board-" + req.Serial[:min(len(req.Serial), 32)]
			if req.Serial == "." || req.Serial == ".." {
				label = hashBoardRegistryLabel(req.Serial)
			}
		}
	}
	if !validRegistryLabel(label) {
		if req.Label != nil {
			if boardRegistryLabel.MatchString(label) {
				return "", &QueueFailure{400, "pending- 和 unprovisioned- 前缀保留给待识别连接"}
			}
			return "", &QueueFailure{400, "标签须为 1–64 位字母、数字、点、下划线或连字符，首位为字母或数字"}
		}
		label = hashBoardRegistryLabel(req.Serial)
	}
	available, err := boardLabelAvailable(ctx, tx, req.Serial, label)
	if err != nil {
		return "", err
	}
	if available {
		return label, nil
	}
	if req.Label == nil {
		label = hashBoardRegistryLabel(req.Serial)
		available, err = boardLabelAvailable(ctx, tx, req.Serial, label)
		if err != nil || available {
			return label, err
		}
	}
	return "", &QueueFailure{409, "标签已被其他设备使用"}
}

func hashBoardRegistryLabel(serial string) string {
	digest := sha256.Sum256([]byte(serial))
	return "board-" + hex.EncodeToString(digest[:6])
}

func resolveRegistryConflict(ctx context.Context, tx *sql.Tx, serial string, req *boardConflictResolution, now float64) error {
	var detected float64
	err := tx.QueryRowContext(ctx, `SELECT detected FROM identity_conflicts WHERE serial=?`, serial).Scan(&detected)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && detected != req.DetectedAt) {
		return &QueueFailure{409, "冲突记录已变化，请重新识别并确认"}
	}
	if err != nil {
		return err
	}
	detail, err := json.Marshal(map[string]any{"reason": strings.TrimSpace(req.Reason), "detected_at": detected})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'identity-conflict-resolved',?)`, serial, now, req.Actor, string(detail)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM identity_conflicts WHERE serial=?`, serial)
	return err
}

func upsertBoardIdentity(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) (*boardRegistryRecord, error) {
	old, err := readBoardRegistryRow(ctx, tx, req.Serial)
	if err != nil {
		return nil, err
	}
	if req.ConflictResolution != nil {
		if old == nil {
			return nil, &QueueFailure{409, "档案不存在，无法核实冲突归属"}
		}
		if err := resolveRegistryConflict(ctx, tx, req.Serial, req.ConflictResolution, now); err != nil {
			return nil, err
		}
	}
	label, err := selectBoardRegistryLabel(ctx, tx, req, old)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO boards(serial,label,info,first_seen,last_seen,last_path,last_dev)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(serial) DO UPDATE SET label=excluded.label,info=excluded.info,
		last_seen=excluded.last_seen,last_path=excluded.last_path,last_dev=excluded.last_dev`,
		req.Serial, label, string(req.Info), now, now, req.Path, req.Device); err != nil {
		return nil, err
	}
	if err := bindBoardConnection(ctx, tx, req.Serial, req.ConnectionID, now); err != nil {
		return nil, err
	}
	return readBoardRegistryRow(ctx, tx, req.Serial)
}

func registerObservedBMC(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) (*boardRegistryRecord, error) {
	var conflicted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)`,
		req.Serial).Scan(&conflicted); err != nil {
		return nil, err
	}
	if conflicted {
		return nil, &QueueFailure{409, "BMC observation cannot resolve a board identity conflict"}
	}
	old, err := readBoardRegistryRow(ctx, tx, req.Serial)
	if old != nil || err != nil {
		return old, err
	}
	label, err := selectBoardRegistryLabel(ctx, tx, req, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO boards(serial,label,info,first_seen,last_seen,last_path,last_dev)
		VALUES(?,?,?,?,?,'','') ON CONFLICT(serial) DO NOTHING`,
		req.Serial, label, string(req.Info), now, now); err != nil {
		return nil, err
	}
	return readBoardRegistryRow(ctx, tx, req.Serial)
}

func promoteBoardIdentity(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64, observed bool) (*boardRegistryRecord, error) {
	old, err := readBoardRegistryRow(ctx, tx, req.OldSerial)
	if err != nil {
		return nil, err
	}
	var occupied, held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards WHERE serial=?
		UNION ALL SELECT 1 FROM identity_conflicts WHERE serial=?),
		EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)`,
		req.Serial, req.Serial, "board:"+req.OldSerial).Scan(&occupied, &held); err != nil {
		return nil, err
	}
	type facts struct {
		Source string `json:"serial_source"`
		Status string `json:"identity_status"`
	}
	var previous, selected facts
	if old == nil || occupied || json.Unmarshal(old.Info, &previous) != nil || previous.Status != "provisional" ||
		json.Unmarshal(req.Info, &selected) != nil || selected.Source != "eeprom-onie" || selected.Status != "confirmed" {
		return nil, &QueueFailure{409, "候选档案或 EEPROM 正式身份不满足自动迁移条件"}
	}
	if observed {
		// Recheck the same evidence inside the write transaction. An older
		// caller may still submit a separate administrator-approved promotion.
		var proof struct {
			Marker string `json:"boot_marker"`
			EEPROM string `json:"eeprom_serial"`
		}
		var conflict bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)`, req.OldSerial).Scan(&conflict); err != nil {
			return nil, err
		}
		if conflict || previous.Source != "boot-marker" || req.Path == "" || old.LastPath != req.Path ||
			json.Unmarshal(req.Info, &proof) != nil || proof.Marker != req.OldSerial || proof.EEPROM != req.Serial {
			return nil, &QueueFailure{409, "boot marker no longer matches this serial attachment"}
		}
	}
	if err := checkLinkPaths(ctx, tx, req.OldSerial, linkMaintenance); err != nil {
		return nil, err
	}
	if held {
		return nil, &QueueFailure{409, "开发板刷机维护占用尚未释放，不能修改身份"}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys=ON`); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE boards SET serial=?,info=?,last_seen=?,last_path=?,last_dev=?
		WHERE serial=?`, req.Serial, string(req.Info), now, req.Path, req.Device, req.OldSerial); err != nil {
		return nil, err
	}
	if err := migrateBoardReferences(ctx, tx, req.OldSerial, req.Serial, now); err != nil {
		return nil, err
	}
	if err := bindBoardConnection(ctx, tx, req.Serial, req.ConnectionID, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,'service','identity-promoted',?)`, req.Serial, now, req.OldSerial); err != nil {
		return nil, err
	}
	return readBoardRegistryRow(ctx, tx, req.Serial)
}

func mutateBoardIdentity(ctx context.Context, db *sql.Conn, req boardIdentityRequest) (boardIdentityReply, error) {
	return mutateObservedIdentity(ctx, db, req, nil)
}

func mutateObservedIdentity(ctx context.Context, db *sql.Conn, req boardIdentityRequest, valid func() bool) (boardIdentityReply, error) {
	if err := validateBoardIdentity(req); err != nil {
		return boardIdentityReply{}, err
	}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (reply boardIdentityReply, err error) {
		now := desktopJournalTime()
		if valid != nil && !valid() {
			return reply, &QueueFailure{409, "serial attachment expired before admission"}
		}
		switch req.Action {
		case "bind":
			reply.Board, err = upsertBoardIdentity(ctx, tx, req, now)
		case "register-observed-bmc":
			reply.Board, err = registerObservedBMC(ctx, tx, req, now)
		case "bind-slot-control":
			reply.Board, err = bindSlotControl(ctx, tx, req, now)
		case "pair-slot-control":
			reply.Pairing, err = pairSlotControl(ctx, tx, req, now)
			if err == nil {
				changed := true
				reply.Changed = &changed
			}
		case "bind-uart-identify":
			var pairing *slotPairingReply
			reply.Board, pairing, err = bindUARTIdentify(ctx, tx, req, now)
			reply.Pairing = pairing
		case "rename":
			reply.Board, err = renameBoardRegistry(ctx, tx, req, now)
		case "rename-attachment":
			err = renameRegistryAttachment(ctx, tx, req)
			if err == nil {
				reply.Label = *req.Label
			}
		case "promote":
			reply.Board, err = promoteBoardIdentity(ctx, tx, req, now, valid != nil)
		case "attach-connection":
			var registered bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards b WHERE b.serial=?
				AND NOT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=b.serial))`, req.Serial).Scan(&registered)
			if err == nil && !registered {
				err = &QueueFailure{409, "board identity is missing or conflicts with another attachment"}
			}
			if port := req.reopened; err == nil && port != nil {
				// Record the new tty/COM number with the new connection. This
				// is not a new identification or a change of USB location.
				var device string
				err = tx.QueryRowContext(ctx, `UPDATE boards SET last_dev=? WHERE serial=? AND last_path=? RETURNING last_dev`,
					port.Device, req.Serial, port.Path).Scan(&device)
				if errors.Is(err, sql.ErrNoRows) {
					err = boardSwitchStale
				}
			}
			if err == nil {
				err = bindBoardConnection(ctx, tx, req.Serial, req.ConnectionID, now)
			}
			changed := err == nil
			reply.Changed = &changed
		case "touch":
			_, err = tx.ExecContext(ctx, `UPDATE boards SET last_seen=? WHERE serial=?`, now, req.Serial)
			reply.LastSeen = &now
		case "mark-conflict":
			_, err = tx.ExecContext(ctx, `INSERT INTO identity_conflicts(serial,detected) VALUES(?,?)
				ON CONFLICT(serial) DO NOTHING`, req.Serial, now)
			if err == nil {
				reply.DetectedAt = new(float64)
				err = tx.QueryRowContext(ctx, `SELECT detected FROM identity_conflicts WHERE serial=?`, req.Serial).
					Scan(reply.DetectedAt)
			}
		case "record-identification", "record-adb-path":
			if req.SourceEvent == "slot-verified" {
				err = verifySlotControl(ctx, tx, req, now)
				changed := err == nil
				reply.Changed = &changed
				break
			}
			detail := []rune(req.Path)
			if len(detail) > 2048 {
				detail = detail[:2048]
			}
			actor, event := "service", req.SourceEvent
			if req.Action == "record-adb-path" {
				actor, event = "collector", "adb-usb-path"
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
				VALUES(?,?,?,?,?)`, req.Serial, now, actor, event, string(detail))
			changed := err == nil
			reply.Changed = &changed
		case "set-log-alias":
			err = setBoardArchiveAlias(ctx, tx, req, now)
			changed := err == nil
			reply.Changed = &changed
		}
		if err == nil {
			connectionID := ""
			if req.ConnectionID != nil {
				connectionID = *req.ConnectionID
			}
			switch req.Action {
			case "bind", "bind-slot-control", "bind-uart-identify":
				if err = ensurePortIntervals(ctx, tx); err == nil {
					err = recordPortInterval(ctx, tx, req.Serial, req.Path, req.PortAlias, connectionID,
						identityPortSource(req.Action), now)
				}
				err = portHistoryFailure(err)
			case "promote":
				if err = ensurePortIntervals(ctx, tx); err == nil {
					err = promotePortInterval(ctx, tx, req.Serial, req.Path, req.PortAlias, connectionID, now)
				}
				err = portHistoryFailure(err)
			}
		}
		if err == nil && (req.Action == "bind" || req.Action == "promote" ||
			req.Action == "bind-slot-control" || req.Action == "bind-uart-identify") {
			err = clearPendingBoardSwitch(ctx, tx, req, now)
		}
		if err == nil && valid != nil && !valid() {
			return reply, &QueueFailure{409, "serial attachment changed before commit"}
		}
		return reply, err
	})
}

func setBoardArchiveAlias(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) error {
	item := *req.ArchiveAlias
	if req.Actor == "" {
		return saveArchiveAlias(ctx, tx, req.Serial, item)
	}
	var previous string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(
		(SELECT alias FROM log_aliases WHERE serial=? AND kind=? AND name=?),'')`,
		req.Serial, item.Kind, item.Name).Scan(&previous); err != nil {
		return err
	}
	if previous == item.Alias {
		return nil
	}
	if err := saveArchiveAlias(ctx, tx, req.Serial, item); err != nil {
		return err
	}
	detail, _ := json.Marshal(map[string]any{"kind": item.Kind, "name": item.Name, "cleared": item.Alias == ""})
	_, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'log-alias-changed',?)`, req.Serial, now, req.Actor, string(detail))
	return err
}

func migrateBoardReferences(ctx context.Context, tx *sql.Tx, oldSerial, serial string, now float64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO connection_identities(connection_id,serial,identified)
		SELECT DISTINCT connection_id,serial,? FROM task_targets WHERE serial=?
		ON CONFLICT(connection_id) DO NOTHING`, now, oldSerial); err != nil {
		return err
	}
	// Historical task targets deliberately keep the original serial. Known
	// live ownership and artifacts follow the same board to the new serial.
	for _, statement := range []string{
		"UPDATE sessions SET serial=? WHERE serial=?",
		"UPDATE events SET serial=? WHERE serial=?",
		"UPDATE commands SET serial=? WHERE serial=?",
		"UPDATE connection_identities SET serial=? WHERE serial=?",
		"UPDATE transfer_artifacts SET serial=? WHERE serial=?",
	} {
		if _, err := tx.ExecContext(ctx, statement, serial, oldSerial); err != nil {
			return err
		}
	}
	return nil
}
