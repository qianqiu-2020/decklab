package stationtask

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const terminalAuditSchema = 17
const terminalCommandDefaultLimit = 20

// A 64 KiB terminal request can contain over 4,096 short newline-delimited commands.
const maxTerminalCommands = 32768
const maxTerminalCommandBytes = 2048

var terminalAuditInvalid = &QueueFailure{400, "invalid terminal input audit request"}
var terminalAuditUnavailable = &QueueFailure{503, "terminal input audit unavailable"}
var terminalAuditBoard = &QueueFailure{409, "terminal input audit board identity changed"}
var terminalAuditKey = regexp.MustCompile(`^[0-9a-f]{32}$`)

var terminalCommandSecret = regexp.MustCompile(`(?i)(\b(password|passwd|passphrase|token|secret|api[_-]?key)\s*[:=]|--(password|passwd|passphrase|token|secret|api[_-]?key)(\s|=|$)|\b(authorization\s*:\s*(bearer|basic)|sshpass\s+-p)\b|://[^/@\s:]+:[^/@\s]+@)`)
var terminalCommandInternal = regexp.MustCompile(`(?i)__(sd_|decklab_)|\bSERIALD_(BEGIN|END)\b`)
var terminalCommandSetup = regexp.MustCompile(`^(stty echoctl( -ixon -ixoff)? rows \d+ cols \d+ && printf '\\033\[8;|if command -v infocmp >/dev/null 2>&1 && infocmp xterm-256color\b)`)

type terminalInputAuditRequest struct {
	Action   string   `json:"action"`
	Serial   string   `json:"serial"`
	AuditKey string   `json:"audit_key"`
	SID      string   `json:"sid"`
	Actor    string   `json:"actor"`
	Commands []string `json:"commands"`
	Limit    int      `json:"limit"`
}

type terminalInputCommand struct {
	Command   string  `json:"command"`
	FirstUsed float64 `json:"first_used"`
	LastUsed  float64 `json:"last_used"`
	UseCount  int64   `json:"use_count"`
}

type terminalInputAuditReply struct {
	AuditKey string                  `json:"audit_key"`
	Commands *[]terminalInputCommand `json:"commands,omitempty"`
}

type terminalInputAudit struct {
	main        *sql.Conn
	files       terminalAuditFiles
	writeShards bool
	secret      [32]byte
	mainLock    sync.Mutex
	shardWrites terminalShardWrites
}

func newTerminalInputAudit(conn *sql.Conn, base string, writeShards bool) *terminalInputAudit {
	audit := &terminalInputAudit{main: conn, files: terminalAuditFiles{filepath.Join(base, "terminal-input-audits")},
		writeShards: writeShards}
	rand.Read(audit.secret[:])
	return audit
}

// Each shard connection is scoped to one request, so registry shutdown has
// no additional file handles to close.
func (a *terminalInputAudit) close() {}

func (a *terminalInputAudit) handle(ctx context.Context, req terminalInputAuditRequest) (terminalInputAuditReply, error) {
	if !validTerminalAuditRequest(req) {
		return terminalInputAuditReply{}, terminalAuditInvalid
	}
	switch req.Action {
	case "prepare":
		key, err := a.prepare(ctx, req.Serial)
		return terminalInputAuditReply{AuditKey: key}, a.report(err)
	case "record":
		return terminalInputAuditReply{}, a.report(a.record(ctx, req))
	default:
		a.mainLock.Lock()
		defer a.mainLock.Unlock()
		return a.commandReply(ctx, a.main, req)
	}
}

func (a *terminalInputAudit) commandReply(ctx context.Context, main journalReader, req terminalInputAuditRequest) (terminalInputAuditReply, error) {
	if req.Action != "commands" || !validTerminalAuditRequest(req) {
		return terminalInputAuditReply{}, terminalAuditInvalid
	}
	if req.Limit == 0 {
		req.Limit = terminalCommandDefaultLimit
	}
	commands, err := a.commands(ctx, main, req.Serial, req.Limit)
	return terminalInputAuditReply{Commands: &commands}, a.report(err)
}

func validTerminalAuditRequest(req terminalInputAuditRequest) bool {
	if !validRegistrySerial(req.Serial) || !utf8.ValidString(req.Serial) {
		return false
	}
	switch req.Action {
	case "prepare", "commands":
		if req.AuditKey != "" || req.SID != "" || req.Actor != "" || len(req.Commands) != 0 {
			return false
		}
	case "record":
		if !terminalAuditLabel(req.SID, 256) || !terminalAuditLabel(req.Actor, 320) || len(req.Commands) > maxTerminalCommands {
			return false
		}
	default:
		return false
	}
	return req.Limit >= 0 && req.Limit <= 100 && (req.Action == "commands" || req.Limit == 0)
}

func (a *terminalInputAudit) report(err error) error {
	var failure *QueueFailure
	if err == nil || errors.As(err, &failure) || errors.Is(err, ErrJournalConnection) {
		return err
	}
	// Keep database paths and command strings out of the wire response.
	return terminalAuditUnavailable
}

func terminalAuditLabel(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(ch rune) bool { return ch < 32 || ch == 127 })
}

func reusableTerminalCommand(command string) bool {
	if command == "" || len(command) > maxTerminalCommandBytes || !utf8.ValidString(command) ||
		strings.ContainsFunc(command, func(ch rune) bool { return ch < 32 && ch != '\t' || ch == 127 }) ||
		terminalCommandInternal.MatchString(command) || terminalCommandSetup.MatchString(command) {
		return false
	}
	secretProbe := strings.Map(func(ch rune) rune {
		if ch > 127 && unicode.IsSpace(ch) {
			return ' '
		}
		return ch
	}, command)
	if terminalCommandSecret.MatchString(secretProbe) {
		return false
	}
	switch strings.TrimSpace(command) {
	case "{", "}", "(", ")", "then", "do", "else", "fi", "done", "esac", ";;", "":
		return false
	}
	return true
}

func (a *terminalInputAudit) ticket(serial, key string) string {
	h := hmac.New(sha256.New, a.secret[:])
	h.Write([]byte(serial))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return key + "." + hex.EncodeToString(h.Sum(nil))
}

func (a *terminalInputAudit) checkTicket(serial, ticket string) (string, bool) {
	key, _, found := strings.Cut(ticket, ".")
	return key, found && terminalAuditKey.MatchString(key) && hmac.Equal([]byte(ticket), []byte(a.ticket(serial, key)))
}

type terminalAuditBoardIdentity struct {
	rowID     int64
	firstSeen float64
}

func readTerminalAuditBoard(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, serial string) (terminalAuditBoardIdentity, error) {
	var identity terminalAuditBoardIdentity
	err := db.QueryRowContext(ctx, "SELECT rowid,first_seen FROM boards WHERE serial=?", serial).
		Scan(&identity.rowID, &identity.firstSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return identity, terminalAuditBoard
	}
	return identity, err
}

func terminalAuditRoute(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, serial string) (string, error) {
	var key string
	err := db.QueryRowContext(ctx, "SELECT audit_key FROM terminal_audit_routes WHERE serial=?", serial).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err == nil && !terminalAuditKey.MatchString(key) {
		return "", terminalAuditUnavailable
	}
	return key, err
}

func (a *terminalInputAudit) ensureRoute(ctx context.Context, serial string) (string, error) {
	a.mainLock.Lock()
	key, err := terminalAuditRoute(ctx, a.main, serial)
	if err != nil || key != "" {
		a.mainLock.Unlock()
		return key, err
	}
	identity, err := readTerminalAuditBoard(ctx, a.main, serial)
	a.mainLock.Unlock()
	if err != nil {
		return "", err
	}
	var random [16]byte
	rand.Read(random[:])
	candidate := hex.EncodeToString(random[:])
	if err := a.files.provision(ctx, candidate); err != nil {
		return "", err
	}
	a.mainLock.Lock()
	key, err = desktopTransaction(ctx, a.main, func(tx *sql.Tx) (string, error) {
		current, err := readTerminalAuditBoard(ctx, tx, serial)
		if err != nil {
			return "", err
		}
		if current != identity {
			return "", terminalAuditBoard
		}
		key, err := terminalAuditRoute(ctx, tx, serial)
		if err != nil || key != "" {
			return key, err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO terminal_audit_routes VALUES (?,?)", serial, candidate)
		return candidate, err
	})
	a.mainLock.Unlock()
	// An unacknowledged main commit may already reference this file.
	if (err != nil || key != candidate) && !errors.Is(err, ErrJournalConnection) {
		a.files.discard(candidate)
	}
	return key, err
}

func (a *terminalInputAudit) prepare(ctx context.Context, serial string) (string, error) {
	if !a.writeShards {
		a.mainLock.Lock()
		defer a.mainLock.Unlock()
		_, err := readTerminalAuditBoard(ctx, a.main, serial)
		return "", err
	}
	job, err := a.admitPrepare(ctx, terminalInputAuditRequest{Action: "prepare", Serial: serial})
	if err != nil {
		return "", err
	}
	result, err := job.run(ctx)
	return result.AuditKey, err
}

func (a *terminalInputAudit) prepareShard(ctx context.Context, serial, key string, snapshot terminalAuditFileSnapshot) (string, error) {
	db, err := a.files.openChecked(ctx, key, "rw", snapshot)
	if err != nil {
		return "", err
	}
	if err := db.Close(); err != nil {
		return "", err
	}
	return a.ticket(serial, key), nil
}

func (a *terminalInputAudit) record(ctx context.Context, req terminalInputAuditRequest) error {
	if !a.writeShards {
		if req.AuditKey != "" {
			return terminalAuditInvalid
		}
		a.mainLock.Lock()
		defer a.mainLock.Unlock()
		return recordTerminalInput(ctx, a.main, req, "", false)
	}
	var key string
	var err error
	if req.AuditKey == "" {
		key, err = a.ensureRoute(ctx, req.Serial)
	} else {
		key, err = a.establishedRecordKey(ctx, req)
	}
	if err != nil {
		return err
	}
	if previous := a.shardWrites.previous(key); previous != nil {
		select {
		case <-previous:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	snapshot, err := a.files.check(key)
	if err != nil {
		return err
	}
	return a.recordShard(ctx, req, key, snapshot)
}

func (a *terminalInputAudit) establishedRecordKey(ctx context.Context, req terminalInputAuditRequest) (string, error) {
	key, valid := a.checkTicket(req.Serial, req.AuditKey)
	if !valid {
		return "", terminalAuditInvalid
	}
	// A verified serial rename moves the route. The prepared input still
	// belongs to the same immutable audit file.
	a.mainLock.Lock()
	defer a.mainLock.Unlock()
	var routed bool
	err := a.main.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM terminal_audit_routes WHERE audit_key=?)", key).Scan(&routed)
	if err != nil {
		return "", err
	}
	if !routed {
		return "", terminalAuditBoard
	}
	return key, nil
}

func (a *terminalInputAudit) recordShard(ctx context.Context, req terminalInputAuditRequest, key string, snapshot terminalAuditFileSnapshot) error {
	db, err := a.files.openChecked(ctx, key, "rw", snapshot)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := recordTerminalInput(ctx, conn, req, key, true); err != nil {
		// An uncertain shard commit affects this input only. The main
		// registry connection still owns all other board state.
		if errors.Is(err, ErrJournalConnection) {
			return terminalAuditUnavailable
		}
		return err
	}
	return nil
}

func recordTerminalInput(ctx context.Context, conn *sql.Conn, req terminalInputAuditRequest, key string, shard bool) error {
	actor := []rune(req.Actor)
	if len(actor) > 80 {
		req.Actor = string(actor[:80])
	}
	_, err := desktopTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		now := desktopJournalTime()
		serial := req.Serial
		if shard {
			serial = key
			if _, err := tx.ExecContext(ctx, "INSERT INTO input_audit(ts,actor,sid) VALUES (?,?,?)", now, req.Actor, req.SID); err != nil {
				return false, err
			}
		} else {
			if _, err := readTerminalAuditBoard(ctx, tx, serial); err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'session-send',?)",
				serial, now, req.Actor, "request: sid="+req.SID); err != nil {
				return false, err
			}
		}
		for _, command := range req.Commands {
			if strings.HasPrefix(command, " ") || !reusableTerminalCommand(command) {
				continue
			}
			stamp := desktopJournalTime()
			if _, err := tx.ExecContext(ctx, `INSERT INTO commands VALUES(?,?,?,?,1) ON CONFLICT(serial,command)
				DO UPDATE SET last_used=excluded.last_used,use_count=commands.use_count+1`, serial, strings.TrimSpace(command),
				stamp, stamp); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	return err
}

func (a *terminalInputAudit) commands(ctx context.Context, main journalReader, serial string, limit int) ([]terminalInputCommand, error) {
	var version int
	if err := main.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return nil, err
	}
	key := ""
	if version >= terminalAuditSchema {
		var err error
		if key, err = terminalAuditRoute(ctx, main, serial); err != nil {
			return nil, err
		}
	}
	if key == "" {
		rows, err := main.QueryContext(ctx, `SELECT command,first_used,last_used,use_count FROM commands
			WHERE serial=? ORDER BY use_count DESC,last_used DESC`, serial)
		return scanTerminalCommands(rows, limit, err)
	}
	db, err := a.files.open(ctx, key, "ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	const query = `SELECT command,first_used,last_used,use_count FROM commands WHERE serial=? ORDER BY command`
	legacy, err := main.QueryContext(ctx, query, serial)
	if err != nil {
		return nil, err
	}
	defer legacy.Close()
	shard, err := db.QueryContext(ctx, query, key)
	if err != nil {
		return nil, err
	}
	defer shard.Close()
	return mergeTerminalCommands(legacy, shard, limit)
}

type terminalCommandCursor struct {
	rows *sql.Rows
	row  terminalInputCommand
	set  bool
	err  error
}

func (c *terminalCommandCursor) next() {
	c.set = c.err == nil && c.rows.Next()
	if !c.set {
		if c.err == nil {
			c.err = c.rows.Err()
		}
		return
	}
	c.err = c.rows.Scan(&c.row.Command, &c.row.FirstUsed, &c.row.LastUsed, &c.row.UseCount)
	c.set = c.err == nil
}

func mergeTerminalCommands(a, b *sql.Rows, limit int) ([]terminalInputCommand, error) {
	legacy, shard := terminalCommandCursor{rows: a}, terminalCommandCursor{rows: b}
	legacy.next()
	shard.next()
	result := make([]terminalInputCommand, 0, limit)
	for legacy.set || shard.set {
		var row terminalInputCommand
		switch {
		case !legacy.set || shard.set && shard.row.Command < legacy.row.Command:
			row = shard.row
			shard.next()
		case !shard.set || legacy.row.Command < shard.row.Command:
			row = legacy.row
			legacy.next()
		default:
			row = legacy.row
			row.FirstUsed = min(row.FirstUsed, shard.row.FirstUsed)
			row.LastUsed = max(row.LastUsed, shard.row.LastUsed)
			row.UseCount += shard.row.UseCount
			legacy.next()
			shard.next()
		}
		if !reusableTerminalCommand(row.Command) {
			continue
		}
		// Keep only the requested top rows while merging ordered streams.
		index := sort.Search(len(result), func(i int) bool {
			return result[i].UseCount < row.UseCount ||
				result[i].UseCount == row.UseCount && result[i].LastUsed < row.LastUsed
		})
		if index == limit {
			continue
		}
		if len(result) < limit {
			result = append(result, terminalInputCommand{})
		}
		copy(result[index+1:], result[index:])
		result[index] = row
	}
	return result, errors.Join(legacy.err, shard.err)
}

func scanTerminalCommands(rows *sql.Rows, limit int, err error) ([]terminalInputCommand, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	data := make([]terminalInputCommand, 0, limit)
	for len(data) < limit && rows.Next() {
		var command terminalInputCommand
		if err := rows.Scan(&command.Command, &command.FirstUsed, &command.LastUsed, &command.UseCount); err != nil {
			return nil, err
		}
		if reusableTerminalCommand(command.Command) {
			data = append(data, command)
		}
	}
	return data, rows.Err()
}
