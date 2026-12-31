package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	preferenceChanged = "设备偏好或连接已变化，请重新加载"
	preferenceInvalid = "设备偏好字段无效"
	preferenceHeld    = "板卡处于刷机占用或恢复保留中"
)

type preferenceBoard struct {
	Label string `json:"label"`
}

type preferencePort struct {
	Label *string         `json:"label,omitempty"`
	Probe json.RawMessage `json:"probe,omitempty"`
}

type preferenceConfiguration struct {
	Version int                        `json:"version"`
	Boards  map[string]preferenceBoard `json:"boards"`
	Ports   map[string]preferencePort  `json:"ports"`
}

type preferenceSnapshot struct {
	Configuration preferenceConfiguration `json:"configuration"`
	Conflicts     []string                `json:"conflicts"`
	Guard         string                  `json:"guard"`
}

type preferenceConnection struct {
	ConnectionID string `json:"connection_id"`
	Serial       string `json:"serial"`
}

type devicePreferencesRequest struct {
	Action      string                          `json:"action"`
	Guard       string                          `json:"guard"`
	Origin      string                          `json:"origin"`
	ClientID    string                          `json:"client_id"`
	Proof       *boardLeaseProof                `json:"proof"`
	Boards      map[string]preferenceBoard      `json:"boards"`
	Ports       map[string]preferencePort       `json:"ports"`
	Connections map[string]preferenceConnection `json:"connections"`
}

type devicePreferencesReply struct {
	Snapshot *preferenceSnapshot `json:"snapshot,omitempty"`
	Checked  bool                `json:"checked,omitempty"`
	Saved    bool                `json:"saved,omitempty"`
}

func forPreferenceRows(ctx context.Context, tx *sql.Tx, query string, visit func(*sql.Rows) error) error {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Read all preference metadata on a single transaction. The collector adds
// live attachment generations when computing the existing public revision.
func readPreferences(ctx context.Context, tx *sql.Tx) (*preferenceSnapshot, error) {
	result := &preferenceSnapshot{
		Configuration: preferenceConfiguration{1, map[string]preferenceBoard{}, map[string]preferencePort{}},
		Conflicts:     []string{},
	}
	err := forPreferenceRows(ctx, tx, "SELECT serial,label FROM boards", func(rows *sql.Rows) error {
		var serial, label string
		if err := rows.Scan(&serial, &label); err != nil {
			return err
		}
		result.Configuration.Boards[serial] = preferenceBoard{label}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = forPreferenceRows(ctx, tx, "SELECT port,label FROM attachment_labels", func(rows *sql.Rows) error {
		var port, label string
		if err := rows.Scan(&port, &label); err != nil {
			return err
		}
		result.Configuration.Ports[port] = preferencePort{Label: &label}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = forPreferenceRows(ctx, tx, "SELECT port,document FROM probe_settings", func(rows *sql.Rows) error {
		var port, document string
		if err := rows.Scan(&port, &document); err != nil {
			return err
		}
		if !json.Valid([]byte(document)) {
			return errors.New("invalid stored probe preferences")
		}
		pref := result.Configuration.Ports[port]
		pref.Probe = json.RawMessage(document)
		result.Configuration.Ports[port] = pref
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = forPreferenceRows(ctx, tx, "SELECT serial FROM identity_conflicts ORDER BY serial", func(rows *sql.Rows) error {
		var serial string
		if err := rows.Scan(&serial); err != nil {
			return err
		}
		result.Conflicts = append(result.Conflicts, serial)
		return nil
	})
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	guard := sha256.Sum256(data)
	result.Guard = hex.EncodeToString(guard[:])
	return result, nil
}

func validPreferenceKey(key string, limit int) bool {
	return key != "" && len(key) <= limit && !strings.ContainsFunc(key, func(ch rune) bool { return ch < 32 })
}

type probePreference struct {
	Mode    string `json:"mode"`
	Command string `json:"command"`
}

func readProbePreference(raw json.RawMessage) (probePreference, bool) {
	var fields map[string]json.RawMessage
	var probe probePreference
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || fields["mode"] == nil ||
		fields["command"] == nil || json.Unmarshal(raw, &probe) != nil ||
		!strings.HasPrefix(string(fields["command"]), `"`) {
		return probe, false
	}
	if probe.Mode == "custom" {
		return probe, len(probe.Command) <= 16384 && strings.TrimSpace(probe.Command) != "" &&
			!strings.ContainsFunc(probe.Command, func(ch rune) bool { return ch < 32 && ch != '\n' && ch != '\t' })
	}
	return probe, (probe.Mode == "linux" || probe.Mode == "manual") && probe.Command == ""
}

func validatePreferencesRequest(req devicePreferencesRequest) error {
	invalid := &QueueFailure{400, preferenceInvalid}
	hasTarget := len(req.Connections) != 0 || req.Proof != nil || req.ClientID != "" || req.Origin != ""
	switch req.Action {
	case "read":
		if hasTarget || req.Guard != "" || len(req.Boards) != 0 || len(req.Ports) != 0 {
			return invalid
		}
		return nil
	case "check", "apply":
		if !desktopDigest.MatchString(req.Guard) || len(req.Boards) > 4096 || len(req.Ports) > 4096 ||
			len(req.Connections) > 8192 || len(req.ClientID) > 80 ||
			(req.Proof != nil && !validBoardLeaseProof(req.Proof)) {
			return invalid
		}
	default:
		return invalid
	}
	singleProbe := req.Origin == "probe-settings"
	if req.Action == "check" && hasTarget ||
		req.Origin != "" && (!singleProbe || len(req.Boards) != 0 || len(req.Ports) != 1 || len(req.Connections) != 1) {
		return invalid
	}
	for serial, board := range req.Boards {
		if !validPreferenceKey(serial, 100) || !validRegistryLabel(board.Label) {
			return invalid
		}
	}
	for port, pref := range req.Ports {
		if (!singleProbe && !validPreferenceKey(port, 2048)) || (singleProbe && !validProbePort(port)) ||
			(pref.Label != nil && !validRegistryLabel(*pref.Label)) || singleProbe && pref.Label != nil {
			return invalid
		}
		if singleProbe || pref.Probe != nil {
			if _, ok := readProbePreference(pref.Probe); !ok {
				return invalid
			}
		}
		if _, ok := req.Connections[port]; singleProbe && !ok {
			return invalid
		}
	}
	for port, connection := range req.Connections {
		_, changedPort := req.Ports[port]
		_, changedBoard := req.Boards[connection.Serial]
		if !validProbePort(port) || !validPreferenceKey(connection.ConnectionID, 80) ||
			(!changedPort && !changedBoard) {
			return invalid
		}
	}
	return nil
}

func validProbePort(port string) bool {
	return port != "" && utf8.RuneCountInString(port) <= 4096 && !strings.ContainsRune(port, 0)
}

func preferenceTarget(ctx context.Context, tx *sql.Tx, before *preferenceSnapshot, serial string) error {
	if _, found := before.Configuration.Boards[serial]; !found {
		return &QueueFailure{400, "配置包含尚未登记的板卡，请先识别，或移除该项"}
	}
	if slices.Contains(before.Conflicts, serial) {
		return &QueueFailure{409, "存在身份冲突，请先核实档案归属"}
	}
	var held bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)",
		"board:"+serial).Scan(&held)
	if held {
		return &QueueFailure{423, preferenceHeld}
	}
	return err
}

func checkPreferenceTargets(ctx context.Context, tx *sql.Tx, before *preferenceSnapshot, req devicePreferencesRequest) (map[string]bool, error) {
	audit := make(map[string]bool)
	labels := make(map[string]bool)
	for serial, board := range before.Configuration.Boards {
		replacement, change := req.Boards[serial]
		if change {
			board = replacement
		}
		if labels[board.Label] {
			return nil, &QueueFailure{400, "板卡标签冲突，请为每块板设置不同标签"}
		}
		labels[board.Label] = true
	}
	for _, serial := range slices.Sorted(maps.Keys(req.Boards)) {
		if err := preferenceTarget(ctx, tx, before, serial); err != nil {
			return nil, err
		}
		audit[serial] = true
	}
	now := desktopJournalTime()
	for _, connection := range req.Connections {
		if connection.Serial == "" {
			if err := checkPortLink(ctx, tx, connection.ConnectionID); err != nil {
				return nil, err
			}
			var recorded bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM connection_identities WHERE connection_id=?)",
				connection.ConnectionID).Scan(&recorded)
			if err != nil {
				return nil, err
			}
			if recorded {
				return nil, &QueueFailure{409, preferenceChanged}
			}
			continue
		}
		if err := boardValidateTarget(ctx, tx, connection.Serial, connection.ConnectionID); err != nil {
			return nil, err
		}
		if err := checkLinkPaths(ctx, tx, connection.Serial, linkMaintenance); err != nil {
			return nil, err
		}
		if err := checkBoardHolds(ctx, tx, connection.Serial); err != nil {
			return nil, err
		}
		if err := checkControlLease(ctx, tx, connection.Serial, "web", req.ClientID, req.Proof, now); err != nil {
			return nil, err
		}
		audit[connection.Serial] = true
	}
	return audit, nil
}

func writePreferences(ctx context.Context, tx *sql.Tx, req devicePreferencesRequest, audit map[string]bool) error {
	// Any user label starts with a letter or digit. Temporary labels make
	// swaps atomic under the existing UNIQUE constraint.
	for serial := range req.Boards {
		if _, err := tx.ExecContext(ctx, "UPDATE boards SET label='-preference-'||serial WHERE serial=?", serial); err != nil {
			return err
		}
	}
	for serial, pref := range req.Boards {
		if _, err := tx.ExecContext(ctx, "UPDATE boards SET label=? WHERE serial=?", pref.Label, serial); err != nil {
			return err
		}
	}
	action, detail := "preferences-import", "labels / port preferences"
	for port, pref := range req.Ports {
		if req.Origin == "probe-settings" {
			probe, _ := readProbePreference(pref.Probe)
			action, detail = "probe-settings", probe.Mode
		} else if pref.Label == nil {
			if _, err := tx.ExecContext(ctx, "DELETE FROM attachment_labels WHERE port=?", port); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT INTO attachment_labels(port,label) VALUES(?,?)
			ON CONFLICT(port) DO UPDATE SET label=excluded.label`, port, *pref.Label); err != nil {
			return err
		}
		if pref.Probe == nil {
			if _, err := tx.ExecContext(ctx, "DELETE FROM probe_settings WHERE port=?", port); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT INTO probe_settings(port,document) VALUES(?,?)
			ON CONFLICT(port) DO UPDATE SET document=excluded.document`, port, string(pref.Probe)); err != nil {
			return err
		}
	}
	now := desktopJournalTime()
	for serial := range audit {
		if _, err := tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,'web',?,?)",
			serial, now, action, detail); err != nil {
			return err
		}
	}
	return nil
}

func devicePreferences(ctx context.Context, conn *sql.Conn, req devicePreferencesRequest) (devicePreferencesReply, error) {
	if err := validatePreferencesRequest(req); err != nil {
		return devicePreferencesReply{}, err
	}
	result, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (devicePreferencesReply, error) {
		before, err := readPreferences(ctx, tx)
		if err != nil {
			return devicePreferencesReply{}, err
		}
		if req.Action == "read" {
			return devicePreferencesReply{Snapshot: before}, nil
		}
		if before.Guard != req.Guard {
			return devicePreferencesReply{}, &QueueFailure{409, preferenceChanged}
		}
		audit, err := checkPreferenceTargets(ctx, tx, before, req)
		if err != nil {
			return devicePreferencesReply{}, err
		}
		if req.Action == "check" {
			return devicePreferencesReply{Checked: true}, nil
		}
		if err := writePreferences(ctx, tx, req, audit); err != nil {
			return devicePreferencesReply{}, err
		}
		return devicePreferencesReply{Saved: true}, nil
	})
	var failure *QueueFailure
	if err != nil && !errors.Is(err, ErrJournalConnection) && !errors.As(err, &failure) && ctx.Err() == nil {
		detail := "设备偏好读取失败"
		if req.Action == "apply" {
			detail = "设备偏好保存失败，事务已回滚"
		}
		return devicePreferencesReply{}, &QueueFailure{503, detail}
	}
	return result, err
}
