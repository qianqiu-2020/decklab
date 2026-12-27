//go:build decklab_registry_slice

// Package stationvisual runs registered graphical tests and maintains their
// original, per-turn evidence under the workstation's private storage root.
package stationvisual

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationowner"
)

type Object = map[string]any

type Service struct {
	DesktopAvailable func() bool // optional per-installation check, independent of USB connectivity
	once             sync.Once
	mu               sync.Mutex
	base, root, runs string
	active           map[string]string // run ID to serial
	archived         bool
}

func (s *Service) checkDesktop() error {
	if s.DesktopAvailable != nil && !s.DesktopAvailable() {
		return &Error{Status: 409, Code: "desktop-component-missing", Message: "此工位尚未安装桌面组件"}
	}
	return nil
}

func (s *Service) Init(base, root string, archive bool) {
	s.once.Do(func() {
		s.base, s.root, s.runs = base, root, filepath.Join(base, "visual-runs")
		s.active = map[string]string{}
		s.archived = archive
	})
}

// Idle stays false after a start request returns until its worker finishes cleanup.
func (s *Service) Idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.active) == 0
}

type Error struct {
	Status        int
	Message, Code string
}

func (e *Error) Error() string                 { return e.Message }
func problem(status int, message string) error { return &Error{Status: status, Message: message} }

var runPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var casePattern = regexp.MustCompile(`^[A-Z0-9_-]{1,40}$`)
var appNamePattern = regexp.MustCompile(`^[\pL\pN][\pL\pM\pN ._+()（）-]{0,79}$`)
var accountPattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
var bootPattern = regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func uid() string                   { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func digest(raw []byte) string      { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func str(m Object, k string) string { v, _ := m[k].(string); return v }
func obj(m Object, k string) Object { v, _ := m[k].(Object); return v }
func has(m Object, k string) bool   { _, ok := m[k]; return ok }
func rows(v any) []Object {
	if a, ok := v.([]Object); ok {
		return a
	}
	a, _ := v.([]any)
	r := make([]Object, 0, len(a))
	for _, item := range a {
		if m, ok := item.(Object); ok {
			r = append(r, m)
		}
	}
	return r
}
func find(items any, id string) Object {
	for _, m := range rows(items) {
		if m["id"] == id {
			return m
		}
	}
	return nil
}
func integer(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		if float64(int(n)) == n {
			return int(n)
		}
	case json.Number:
		i, err := strconv.Atoi(string(n))
		if err == nil {
			return i
		}
	}
	return 0
}
func fits(v string, max int) bool { return utf8.ValidString(v) && utf8.RuneCountInString(v) <= max }
func readJSON(path string, max int64, dest any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	f.Close()
	if err != nil {
		return err
	}
	if int64(len(b)) > max || !utf8.Valid(b) {
		return errors.New("invalid graphical test document")
	}
	return json.Unmarshal(b, dest)
}
func saveJSON(path string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	b = append(b, '\n')
	if filepath.Base(path) == "run.json" {
		return stationowner.ReplaceRecord(context.Background(), path, b, nil)
	}
	return stationowner.ReplacePrivate(path, b, nil)
}
