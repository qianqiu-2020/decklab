package stationconfig

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

type Object = map[string]any

const MaxSize = 2 << 20
const scopeLimit = (1 << 20) + (128 << 10)
const scopePrefix = "decklab-local-ha-scope-v1-"

var (
	scopeToken  = regexp.MustCompile("^" + scopePrefix + "[0-9a-f]{32}$")
	ErrInvalid  = errors.New("invalid station settings")
	ErrScope    = errors.New("controller credentials unavailable or changed")
	ErrRevision = errors.New("station configuration changed")
	documents   = map[string]struct {
		env string
		max int64
	}{
		"hardware": {"HARDWARE", 512 << 10}, "profiles": {"PROFILES", 65536}, "flash": {"FLASH", 1 << 20},
		"desktop": {"DESKTOP", 65536}, "agent_tokens": {"AGENT_TOKENS_FILE", 65536},
	}
)

func Digest(doc any) string {
	sum := sha256.Sum256(Canonical(doc))
	return hex.EncodeToString(sum[:])
}
func Clone[T any](v T) T {
	raw, _ := json.Marshal(v)
	var clone T
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	_ = d.Decode(&clone)
	return clone
}
func ObjectAt(doc Object, keys ...string) Object {
	for _, k := range keys {
		doc, _ = doc[k].(Object)
	}
	return doc
}
func parse(raw []byte) (Object, error) {
	if !utf8.Valid(raw) {
		return nil, ErrInvalid
	}
	data, err := strictjson.Decode(raw)
	doc, ok := data.(Object)
	if err != nil || !ok {
		return nil, ErrInvalid
	}
	return doc, nil
}
func valid(doc Object) bool {
	env := ObjectAt(doc, "environment")
	if len(doc) != 3 || doc["version"] != json.Number("1") || env == nil || ObjectAt(doc, "documents") == nil {
		return false
	}
	for k, v := range env {
		value, ok := v.(string)
		if !ok || len(value) > 16384 || strings.ContainsRune(value, 0) || k != "PROBE_COMMAND" && strings.ContainsAny(value, "\r\n") {
			return false
		}
	}
	return true
}

// Earlier v1 files could omit either section. Supply the mutable maps
// only in memory. An explicit null must still fail validation.
func withSections(doc Object) Object {
	if len(doc) >= 3 || doc == nil {
		return doc
	}
	filled := maps.Clone(doc)
	for _, key := range []string{"environment", "documents"} {
		if _, ok := filled[key]; !ok {
			filled[key] = Object{}
		}
	}
	return filled
}

func Saved(path string) (Object, error) {
	raw, e := stationowner.ReadPrivate(path, MaxSize)
	if errors.Is(e, os.ErrNotExist) {
		return Object{"version": json.Number("1"), "environment": Object{}, "documents": Object{}}, nil
	}
	if e != nil {
		return nil, e
	}
	record, e := parse(raw)
	if e != nil || !valid(withSections(record)) {
		return nil, ErrInvalid
	}
	return record, nil
}

type Snapshot struct {
	Saved     Object
	Documents Object
	External  Object
	Revision  string
	key       string
	previous  Object
	legacy    Object
}

// RevisionWithout preserves the original v1 shape for outstanding edits
// and excludes settings that can be applied without a restart.
func (s *Snapshot) RevisionWithout(excluded map[string]bool) string {
	record := s.Saved
	if s.legacy != nil {
		record = s.legacy
	}
	if env := ObjectAt(record, "environment"); len(excluded) > 0 && env != nil {
		record = maps.Clone(record)
		values := maps.Clone(env)
		for name := range excluded {
			delete(values, name)
		}
		record["environment"] = values
	}
	return Digest(Object{"saved": record, "external_documents": s.External})
}

func (s *Snapshot) Get(key string) string {
	if v, ok := ObjectAt(s.Saved, "environment")[key].(string); ok {
		return v
	}
	return os.Getenv("DECKLAB_" + key)
}

func external(path string, limit int64) (Object, error) {
	info, e := os.Stat(path)
	if e != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, ErrInvalid
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, ErrInvalid
	}
	defer f.Close()
	if fi, e := f.Stat(); e != nil || !os.SameFile(info, fi) {
		return nil, ErrInvalid
	}
	raw, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(raw)) > limit {
		return nil, ErrInvalid
	}
	return parse(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
}

func (s *Snapshot) expand(path string) error {
	ha := ObjectAt(s.Saved, "documents", "hardware", "home_assistant")
	for origin, v := range maps.Clone(ha) {
		controller, _ := v.(Object)
		token, _ := controller["secret_token"].(string)
		if !scopeToken.MatchString(token) {
			continue
		}
		if s.key != "" || len(controller) != 2 || !reflect.DeepEqual(controller["slots"], Object{}) {
			return ErrScope
		}
		raw, e := stationowner.ReadPrivate(path+".ha-scopes", scopeLimit)
		if e != nil {
			return ErrScope
		}
		archive, e := parse(raw)
		row := ObjectAt(archive, "scopes", token)
		items := ObjectAt(row, "connections")
		if e != nil || len(archive) != 2 || archive["version"] != json.Number("1") || row["origin"] != origin || items[origin] == nil {
			return ErrScope
		}
		s.key, s.previous = token, row
		delete(ha, origin)
		for k, entry := range items {
			item, ok := entry.(Object)
			_, present := item["controller_tokens"]
			if _, dup := ha[k]; !ok || !present || dup {
				return ErrScope
			}
			ha[k] = Clone(item)
		}
	}
	return nil
}

// A snapshot includes external files in the revision, but never imports one
// into the settings file until that specific document has been edited.
func Load(path string) (*Snapshot, error) {
	for attempt := 0; attempt < 3; attempt++ {
		record, e := Saved(path)
		if e != nil {
			return nil, e
		}
		s := &Snapshot{Saved: Clone(record), External: Object{}}
		if e = s.expand(path); e != nil {
			if now, err := Saved(path); err != nil || reflect.DeepEqual(record, now) {
				return nil, e
			}
			continue
		}
		if len(s.Saved) < 3 {
			s.legacy = s.Saved
			s.Saved = withSections(s.Saved)
		}
		if e = s.resolve(); e != nil {
			return nil, e
		}
		return s, nil
	}
	return nil, ErrScope
}

func Path(base string) string { return filepath.Join(base, "web-settings.json") }

type Transaction struct {
	*Snapshot
	path     string
	lock     *stationowner.Lock
	original []byte
	missing  bool
	written  bool
}

func Begin(path string, expected string) (*Transaction, error) {
	lock, e := stationowner.AcquireFile(path + ".lock")
	if e != nil {
		return nil, e
	}
	s, e := Load(path)
	if e == nil && expected != "" && s.Revision != expected {
		e = ErrRevision
	}
	if e != nil {
		lock.Close()
		return nil, e
	}
	original, e := stationowner.ReadPrivate(path, MaxSize)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		lock.Close()
		return nil, e
	}
	return &Transaction{Snapshot: s, path: path, lock: lock, original: original, missing: e != nil}, nil
}
func (t *Transaction) Close() error { return t.lock.Close() }

// Older installations see an empty slot list for per-controller grants.
// Keep the previous credentials reachable until the settings pointer commits.
func (t *Transaction) project(record Object) (Object, error) {
	ha := ObjectAt(record, "documents", "hardware", "home_assistant")
	inline := Object{}
	for origin, v := range ha {
		c, _ := v.(Object)
		token, _ := c["secret_token"].(string)
		if scopeToken.MatchString(token) {
			return nil, ErrScope
		}
		if _, set := c["controller_tokens"]; set {
			inline[origin] = v
			delete(ha, origin)
		}
	}
	scopes := Object{}
	if t.key != "" {
		scopes[t.key] = t.previous
	}
	if len(inline) != 0 {
		origin := slices.Sorted(maps.Keys(inline))[0]
		key := t.key
		if key == "" || !reflect.DeepEqual(t.previous["connections"], inline) {
			var id [16]byte
			rand.Read(id[:])
			key = scopePrefix + hex.EncodeToString(id[:])
			scopes[key] = Object{"origin": origin, "connections": inline}
		}
		ha[origin] = Object{"secret_token": key, "slots": Object{}}
	}
	return scopes, nil
}

func (t *Transaction) Commit(saved Object, current func() error) error {
	if t.written || !valid(saved) {
		return ErrInvalid
	}
	record := Clone(saved)
	scopes, e := t.project(record)
	if e != nil {
		return e
	}
	data := Canonical(record)
	if len(data) > MaxSize {
		return ErrInvalid
	}
	now, e := Load(t.path)
	if e != nil {
		return e
	}
	if now.Revision != t.Revision {
		return ErrRevision
	}
	if len(scopes) > 0 {
		raw := Canonical(Object{"version": 1, "scopes": scopes})
		if len(raw) > scopeLimit {
			return ErrScope
		}
		if err := stationowner.ReplacePrivate(t.path+".ha-scopes", raw, current); err != nil {
			return err
		}
	}
	if err := stationowner.ReplacePrivate(t.path, data, current); err != nil {
		return err
	}
	t.written = true
	return nil
}

// Restore is only for a definite rejection from the registry, while the
// settings lock remains held. The side file still contains the previous key.
func (t *Transaction) Restore() error {
	if !t.written {
		return nil
	}
	if t.missing {
		return os.Remove(t.path)
	}
	return stationowner.ReplacePrivate(t.path, t.original, nil)
}

// Canonical matches existing clients, which hash a sorted UTF-8 document, using a space after each
// structural colon and comma. Round-trip the typed fields to sort nested keys.
func Canonical(value any) []byte {
	raw, _ := json.Marshal(value)
	var sorted any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	_ = d.Decode(&sorted)
	var buffer bytes.Buffer
	enc := json.NewEncoder(&buffer)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(sorted)
	b := bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'})
	result := make([]byte, 0, len(b))
	inside := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inside && c == '\\' && i+1 < len(b) {
			if i+6 <= len(b) && string(b[i+1:i+5]) == "u202" && (b[i+5] == '8' || b[i+5] == '9') {
				result = append(result, 0xe2, 0x80, 0xa8+(b[i+5]-'8'))
				i += 5
			} else {
				result = append(result, c, b[i+1])
				i++
			}
			continue
		}
		result = append(result, c)
		if c == '"' {
			inside = !inside
		}
		if !inside && (c == ',' || c == ':') {
			result = append(result, ' ')
		}
	}
	return result
}
