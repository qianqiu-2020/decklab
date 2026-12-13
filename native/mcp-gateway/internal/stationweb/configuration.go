//go:build decklab_registry_slice

package stationweb

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationsettings"
)

var invalidConfig = errors.New("invalid Web settings")

func initialize(path, password string) error {
	tx, e := stationconfig.Begin(path, "")
	if e != nil {
		return e
	}
	defer tx.Close()
	if tx.Get("AUTH_TOKEN") != "" {
		return invalidConfig
	}
	record := stationconfig.Clone(tx.Saved)
	stationconfig.ObjectAt(record, "environment")["AUTH_TOKEN"] = password
	return tx.Commit(record, nil)
}

// ReadConfig uses the installed settings file and the existing service
// environment. Command-line arguments never contain credentials.
func ReadConfig(base, static string, requireBackend bool) (Config, error) {
	if base == "" || static == "" {
		return Config{}, invalidConfig
	}
	settings := stationsettings.New(base, "web")
	if settings.Err() != nil {
		return Config{}, invalidConfig
	}
	settings.OverrideDefaults(map[string]string{"STATIC": static})
	env := settings.Environment()
	cfg := Config{RequireLogin: true, Settings: settings, StaticRoot: env["STATIC"], Language: env["UI_LANGUAGE"], Password: env["AUTH_TOKEN"], PublicOrigin: env["PUBLIC_ORIGIN"]}
	cfg.SavePassword = func(value string) error {
		if e := initialize(stationconfig.Path(base), value); e != nil {
			return e
		}
		settings.RefreshPassword(value)
		return nil
	}
	var e error
	cfg.ShareSeconds, e = strconv.ParseInt(env["SHARE_SECONDS"], 10, 64)
	if e != nil || cfg.ShareSeconds < 60 || cfg.ShareSeconds > 30*86400 {
		return Config{}, invalidConfig
	}
	cfg.ServiceTokens, e = stationsettings.AgentTokens(stationconfig.ObjectAt(settings.Documents(), "agent_tokens"), cfg.Password)
	if e != nil {
		return Config{}, invalidConfig
	}
	if remote := env["BACKEND_URL"]; remote != "" {
		cfg.Backend, e = Remote(remote, env["BACKEND_TOKEN"], env["BACKEND_CA"])
	} else if requireBackend {
		return Config{}, invalidConfig
	} else {
		cfg.Backend, e = Unix(env["SOCKET"])
	}
	if e != nil {
		return Config{}, e
	}
	if raw, e := os.ReadFile(filepath.Join(cfg.StaticRoot, "installation.json")); e == nil {
		info, _ := decode(raw)
		cfg.PackageVersion = str(info, "version")
		cfg.Version = cfg.PackageVersion
	}
	return cfg, nil
}
