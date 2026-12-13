//go:build decklab_registry_slice

package stationagent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
)

type Object = map[string]any
type Error struct {
	Status  int
	Message string
	Details Object
}

func (e *Error) Error() string             { return e.Message }
func fail(code int, message string) *Error { return &Error{Status: code, Message: message} }
func str(v any) string                     { a, _ := v.(string); return a }
func obj(v any) Object                     { a, _ := v.(Object); return a }
func yes(v any) bool                       { a, _ := v.(bool); return a }
func number(v any) int                     { a, _ := strconv.Atoi(fmt.Sprint(v)); return a }
func first(a ...any) string {
	for _, v := range a {
		if s := str(v); s != "" {
			return s
		}
	}
	return ""
}
func limit(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:min(len(r), n)])
}
func objects(v any) []Object {
	if a, ok := v.([]Object); ok {
		return a
	}
	a, _ := v.([]any)
	out := make([]Object, len(a))
	for i, v := range a {
		out[i] = obj(v)
	}
	return out
}
func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }
func NewID() string         { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func integer(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), int64(int(n)) == n
	case float64:
		return int(n), float64(int(n)) == n
	case json.Number:
		x, e := strconv.Atoi(n.String())
		return x, e == nil
	}
	return 0, false
}
func picked(v Object, fields ...string) Object {
	out := Object{}
	for _, k := range fields {
		if a, ok := v[k]; ok {
			out[k] = a
		}
	}
	return out
}
