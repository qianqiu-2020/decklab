//go:build decklab_registry_slice

package stationweb

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationsettings"
)

var invalidConfig = errors.New("invalid Web settings")

// The installer leaves a language hint in the active data directory. An
// empty hint lets the browser choose when the host setting is automatic.
func defaultLanguage(base, preferred string) string {
	if one(preferred, "en", "zh-CN") {
		return preferred
	}
	path := filepath.Join(base, "ui-language.txt")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const limit, bom = 32, "\uFEFF"
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit+len(bom)+1)))
	value := strings.TrimPrefix(string(raw), bom)
	if err != nil || len(value) > limit {
		return ""
	}
	if value = strings.TrimSpace(value); one(value, "en", "zh-CN") {
		return value
	}
	return ""
}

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
func ReadConfig(base, static string) (Config, error) {
	if base == "" || static == "" {
		return Config{}, invalidConfig
	}
	settings := stationsettings.New(base, "web")
	if settings.Err() != nil {
		return Config{}, invalidConfig
	}
	settings.OverrideDefaults(map[string]string{"STATIC": static})
	env := settings.Environment()
	cfg := Config{RequireLogin: true, Settings: settings, StaticRoot: env["STATIC"],
		Language: defaultLanguage(env["BASE"], env["UI_LANGUAGE"]), Password: env["AUTH_TOKEN"], PublicOrigin: env["PUBLIC_ORIGIN"]}
	// The picker should not depend on a successful public catalog request.
	// Use the same source rules as the collector without publishing its URLs.
	sources, _ := stationimage.Sources(env["IMAGE_INTERNAL_BROWSE"], env["IMAGE_INTERNAL_DOWNLOAD"])
	_, cfg.internalImageCatalog = sources["internal"]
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
	cfg.Backend, e = Unix(env["SOCKET"])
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
