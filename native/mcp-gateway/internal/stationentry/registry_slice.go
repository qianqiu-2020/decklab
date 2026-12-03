//go:build decklab_registry_slice

package stationentry

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
	_ "modernc.org/sqlite"
)

const registryMarker = "decklab-native-registry-single-writer-v1\n"
const registryAppID = 0x444c5247
const desktopRuntime = "desktop"
const boardRuntime = "board"
const stationRuntime = "station"

var registryEpochPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func init() { runRegistryService = serveRegistrySlice }

type registryAttach struct {
	Version       int    `json:"version"`
	Operation     string `json:"operation"`
	Epoch         string `json:"epoch"`
	ApplicationID int    `json:"application_id"`
	Schema        int    `json:"schema"`
	Runtime       string `json:"runtime"`
}

func readRegistryAttach(input *bufio.Reader) (registryAttach, error) {
	var attach registryAttach
	line, err := input.ReadSlice('\n')
	if err != nil {
		return attach, errors.New("missing complete native registry attachment")
	}
	document, err := strictjson.Decode(line)
	fields, object := document.(map[string]any)
	if err != nil || !utf8.Valid(line) || !object || len(fields) < 5 || len(fields) > 6 {
		return attach, errors.New("invalid native registry attachment")
	}
	for _, name := range []string{"version", "operation", "epoch", "application_id", "schema"} {
		if _, exists := fields[name]; !exists {
			return attach, errors.New("invalid native registry attachment")
		}
	}
	if len(fields) == 6 && fields["runtime"] != desktopRuntime && fields["runtime"] != boardRuntime &&
		fields["runtime"] != stationRuntime {
		return attach, errors.New("invalid native registry attachment")
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&attach) != nil || attach.Version != stationtask.RegistryProtocolVersion || attach.Operation != "attach" ||
		!registryEpochPattern.MatchString(attach.Epoch) || attach.ApplicationID != registryAppID ||
		(attach.Schema != 16 && attach.Schema != 17) {
		return attach, errors.New("invalid native registry attachment")
	}
	return attach, nil
}

func markedRegistry(base string) (string, os.FileInfo, error) {
	if !filepath.IsAbs(base) {
		return "", nil, errors.New("absolute registry directory required")
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil || strings.HasPrefix(filepath.ToSlash(base), "//") {
		return "", nil, errors.New("local registry directory required")
	}
	marker := filepath.Join(base, ".single-writer.fixture")
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(registryMarker)) {
		return "", nil, errors.New("native registry service requires a marked fixture")
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != registryMarker {
		return "", nil, errors.New("native registry service requires a marked fixture")
	}
	path := filepath.Join(base, "registry.sqlite3")
	info, err = registryFileIdentity(path)
	if err != nil {
		return "", nil, errors.New("existing fixture registry must be a regular file")
	}
	return path, info, nil
}

func registryFileIdentity(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("registry file is not regular")
	}
	if runtime.GOOS != "windows" {
		// Closing an unrelated descriptor for an inode can drop SQLite's POSIX
		// byte locks. On POSIX the path stat already contains the identity.
		return info, nil
	}
	// Windows path stat resolves its file ID lazily. Snapshot it from a shared
	// handle so comparison cannot resolve the old path to a replacement file.
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err = file.Stat()
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("registry file is not regular")
	}
	return info, nil
}

func requireCollectorFence(base string) (os.FileInfo, error) {
	path := filepath.Join(base, ".collector-owner.lock")
	info, statErr := registryFileIdentity(path)
	if statErr != nil {
		return nil, errors.New("collector parent must retain the runtime lock")
	}
	lock, err := stationowner.Acquire(base)
	if errors.Is(err, stationowner.ErrBusy) {
		if current, err := registryFileIdentity(path); err == nil && os.SameFile(info, current) {
			return info, nil
		}
	}
	if err == nil {
		_ = lock.Close()
	}
	return nil, errors.New("collector parent must retain the runtime lock")
}

func confirmRegistryAttachment(path string, database, parent os.FileInfo) error {
	current, err := registryFileIdentity(path)
	if err != nil || !os.SameFile(database, current) {
		return errors.New("fixture registry changed during attachment")
	}
	currentParent, err := requireCollectorFence(filepath.Dir(path))
	if err != nil || !os.SameFile(parent, currentParent) {
		return errors.New("collector parent lock changed during attachment")
	}
	return nil
}

func serveRegistrySlice(input io.Reader, output io.Writer, base string) (err error) {
	reader := bufio.NewReaderSize(input, stationtask.MaxRegistryRequestBytes)
	attach, err := readRegistryAttach(reader)
	if err != nil {
		return err
	}
	path, before, err := markedRegistry(base)
	if err != nil {
		return err
	}
	parent, err := requireCollectorFence(filepath.Dir(path))
	if err != nil {
		return err
	}
	filePath := filepath.ToSlash(path)
	if !strings.HasPrefix(filePath, "/") {
		filePath = "/" + filePath
	}
	uri := url.URL{Scheme: "file", Path: filePath, OmitHost: true}
	uri.RawQuery = url.Values{"mode": {"rw"}, "_pragma": {"busy_timeout(750)"}, "_txlock": {"immediate"}}.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	version, sourceID, err := pinRegistry(ctx, conn, attach.Schema)
	if err != nil {
		return err
	}
	if err := confirmRegistryAttachment(path, before, parent); err != nil {
		return err
	}
	var recovered *int
	var recoverTasks func(context.Context, *sql.Conn) (int, error)
	switch attach.Runtime {
	case desktopRuntime:
		recoverTasks = stationtask.RecoverDesktop
	case boardRuntime:
		recoverTasks = stationtask.RecoverBoard
	case stationRuntime:
		recoverTasks = stationtask.RecoverStation
	}
	if recoverTasks != nil {
		count, err := recoverTasks(ctx, conn)
		if err != nil {
			return err
		}
		if err := confirmRegistryAttachment(path, before, parent); err != nil {
			return err
		}
		recovered = &count
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ready := struct {
		Version       int    `json:"version"`
		Epoch         string `json:"epoch"`
		Status        string `json:"status"`
		ApplicationID int    `json:"application_id"`
		Schema        int    `json:"schema"`
		SQLite        string `json:"sqlite"`
		SQLiteSource  string `json:"sqlite_source_id"`
		Runtime       string `json:"runtime,omitempty"`
		Recovered     *int   `json:"recovered,omitempty"`
	}{stationtask.RegistryProtocolVersion, attach.Epoch, "ready", registryAppID, attach.Schema, version, sourceID,
		attach.Runtime, recovered}
	if err := json.NewEncoder(output).Encode(ready); err != nil {
		return err
	}
	switch attach.Runtime {
	case desktopRuntime:
		return stationtask.ServeDesktopRegistry(context.Background(), reader, output, conn)
	case boardRuntime:
		return stationtask.ServeBoardRegistry(context.Background(), reader, output, conn)
	case stationRuntime:
		return stationtask.ServeStationRegistry(context.Background(), reader, output, conn)
	default:
		return stationtask.ServeRegistry(context.Background(), reader, output, conn)
	}
}

func pinRegistry(ctx context.Context, conn *sql.Conn, expectedSchema int) (string, string, error) {
	var mode, version, sourceID string
	if err := conn.QueryRowContext(ctx, "PRAGMA locking_mode=EXCLUSIVE").Scan(&mode); err != nil || mode != "exclusive" {
		return "", "", errors.New("registry connection could not set exclusive locking")
	}
	for _, setting := range []string{"PRAGMA foreign_keys=ON", "PRAGMA synchronous=FULL", "BEGIN EXCLUSIVE"} {
		if _, err := conn.ExecContext(ctx, setting); err != nil {
			return "", "", err
		}
	}
	if err := stationtask.VerifyRegistry(ctx, conn); err != nil {
		return "", "", err
	}
	var schema int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&schema); err != nil || schema != expectedSchema {
		return "", "", errors.New("fixture registry schema does not match attachment")
	}
	if err := conn.QueryRowContext(ctx, "SELECT sqlite_version(), sqlite_source_id()").Scan(&version, &sourceID); err != nil {
		return "", "", err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return "", "", err
	}
	return version, sourceID, nil
}
