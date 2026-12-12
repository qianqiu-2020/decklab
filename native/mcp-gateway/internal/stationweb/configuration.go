//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationowner"
)

var invalidConfig = errors.New("invalid Web settings")

func privateObject(path string, max int64) (object, error) {
	raw, err := stationowner.ReadPrivate(path, max)
	if errors.Is(err, stationowner.ErrSettings) {
		return nil, invalidConfig
	}
	if err != nil {
		return nil, err
	}
	return decode(raw)
}
func saved(path string) (object, error) {
	data, e := privateObject(path, 2<<20)
	if errors.Is(e, os.ErrNotExist) {
		return object{"version": json.Number("1"), "environment": object{}, "documents": object{}}, nil
	}
	if e != nil {
		return nil, e
	}
	env, ok := data["environment"].(object)
	_, docs := data["documents"].(object)
	if !ok || !docs || len(data) != 3 || data["version"] != json.Number("1") {
		return nil, invalidConfig
	}
	for k, v := range env {
		text, ok := v.(string)
		if !ok || len(text) > 16384 || strings.ContainsRune(text, 0) || k != "PROBE_COMMAND" && strings.ContainsAny(text, "\r\n") {
			return nil, invalidConfig
		}
	}
	return data, nil
}
func writeSettings(path string, data object) error {
	b, err := json.Marshal(data)
	if err != nil || len(b) > 2<<20 {
		return invalidConfig
	}
	return stationowner.ReplacePrivate(path, b, nil)
}
func initialize(path, password string) error {
	lock, e := stationowner.AcquireFile(path + ".lock")
	if e != nil {
		return e
	}
	defer lock.Close()
	data, e := saved(path)
	if e != nil {
		return e
	}
	env := data["environment"].(object)
	if str(env, "AUTH_TOKEN") != "" {
		return invalidConfig
	}
	env["AUTH_TOKEN"] = password
	return writeSettings(path, data)
}

var actorName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,79}$`)

func tokens(path, password string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	agents, err := privateObject(path, 65536)
	if err != nil {
		return nil, err
	}
	values := map[string]bool{password: true}
	result := map[string]string{}
	for actor, value := range agents {
		v, _ := value.(string)
		if password == "" || actor == "web" || !actorName.MatchString(actor) || utf8.RuneCountInString(v) < 32 || values[v] {
			return nil, invalidConfig
		}
		values[v] = true
		result[actor] = v
	}
	return result, nil
}

// ReadConfig uses the installed settings file and the existing service
// environment. Command-line arguments never contain credentials.
func ReadConfig(base, static string, requireBackend bool) (Config, error) {
	if base == "" || static == "" {
		return Config{}, invalidConfig
	}
	path := filepath.Join(base, "web-settings.json")
	record, e := saved(path)
	if e != nil {
		return Config{}, e
	}
	env := record["environment"].(object)
	get := func(k string) string {
		if val, ok := env[k].(string); ok {
			return val
		}
		return os.Getenv("DECKLAB_" + k)
	}
	cfg := Config{RequireLogin: true, StaticRoot: static, Password: get("AUTH_TOKEN"), PublicOrigin: get("PUBLIC_ORIGIN"), SavePassword: func(value string) error { return initialize(path, value) }}
	cfg.ServiceTokens, e = tokens(get("AGENT_TOKENS_FILE"), cfg.Password)
	if e != nil {
		return Config{}, e
	}
	if remote := get("BACKEND_URL"); remote != "" {
		cfg.Backend, e = Remote(remote, get("BACKEND_TOKEN"), get("BACKEND_CA"))
	} else if requireBackend {
		return Config{}, invalidConfig
	} else {
		path := get("SOCKET")
		if path == "" {
			path = filepath.Join(base, "decklab.sock")
		}
		cfg.Backend, e = Unix(path)
	}
	if e != nil {
		return Config{}, e
	}
	if raw, e := os.ReadFile(filepath.Join(static, "installation.json")); e == nil {
		info, _ := decode(raw)
		cfg.PackageVersion = str(info, "version")
		cfg.Version = cfg.PackageVersion
	}
	return cfg, nil
}
