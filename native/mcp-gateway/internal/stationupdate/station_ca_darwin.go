package stationupdate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationca"
	"decklab/mcp-gateway/internal/stationowner"
)

const macCAFile = "station-root-ca.cer"

// The certificate is a distribution resource, not a setting. Neither the
// enrollment reply nor an administrator's endpoint override can supply it.
func macRootCA(dir, manifest string) ([]byte, error) {
	raw, err := read(filepath.Join(dir, macManifest), maxMacManifest)
	if err != nil || digest(raw) != manifest {
		return nil, errArchive
	}
	files := child(decode(raw), "files")
	if _, ok := files[macCAFile]; !ok {
		return nil, nil
	}
	resource := func(name string, limit int64) ([]byte, error) {
		content, err := read(filepath.Join(dir, name), limit)
		if err != nil || digest(content) != get(child(files, name), "sha256") {
			return nil, errArchive
		}
		return content, nil
	}
	edition, err := resource("release-edition.txt", 128)
	if err != nil || strings.TrimSpace(string(edition)) != "internal" {
		return nil, errArchive
	}
	meta, err := resource("installation.json", 1<<20)
	if err != nil {
		return nil, errArchive
	}
	record := decode(meta)
	if get(record, "profile") != "macos-complete" || record["titanx_worker"] != true || record["platform"] != "darwin-arm64" {
		return nil, errArchive
	}
	return resource(macCAFile, stationca.MaxSize)
}

type macSecurity func(ctx context.Context, args ...string) ([]byte, error)

func macSecurityCommand(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "/usr/bin/security", args...).Output()
}

// An existing item may have more specific trust settings (including an
// explicit denial). Never overwrite it. The browser still checks the actual
// HTTPS origin and the station proof; presence alone cannot verify a server.
func installMacCA(ctx context.Context, home, dir string, der []byte, security macSecurity) string {
	cert, err := stationca.ParseRoot(der)
	if err != nil || ctx.Err() != nil {
		return "unconfirmed"
	}
	find := func() (bool, error) {
		args := []string{"find-certificate", "-a", "-Z"}
		if cn := cert.Subject.CommonName; cn != "" {
			args = append(args, "-c", cn)
		}
		output, err := security(ctx, args...)
		if err != nil {
			return false, err
		}
		want := "SHA-256 hash: " + strings.ToUpper(digest(der))
		for _, line := range strings.Split(string(output), "\n") {
			if strings.EqualFold(strings.TrimSpace(line), want) {
				return true, nil
			}
		}
		return false, nil
	}
	if present, err := find(); err != nil {
		return "unconfirmed"
	} else if present {
		return "present"
	}
	keychain := filepath.Join(home, "Library/Keychains/login.keychain-db")
	if info, err := os.Lstat(keychain); err != nil || !info.Mode().IsRegular() {
		return "unconfirmed"
	}
	// Use a private copy of the verified bytes; the live bundle could be
	// replaced by another update while a native macOS dialog is on screen.
	tmp, err := os.MkdirTemp(dir, ".https-root-")
	if err != nil {
		return "unconfirmed"
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, macCAFile)
	if os.WriteFile(path, der, 0600) != nil || ctx.Err() != nil {
		return "unconfirmed"
	}
	_, err = security(ctx, "add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", keychain, path)
	// A cancelled prompt, timeout or lost reply is never retried. Read the
	// original keychain item once before reporting the outcome.
	present, check := find()
	if err != nil || check != nil || !present {
		return "unconfirmed"
	}
	return "installed"
}

func (m *macStation) saveCAStatus(hash, state string) string {
	_ = write(filepath.Join(m.dir, "https-root.json"), object{"manifest": hash, "state": state})
	return state
}

func (m *macStation) caStatus(hash string) string {
	status := readObject(filepath.Join(m.dir, "https-root.json"), 1024)
	if get(status, "manifest") == hash {
		switch value := get(status, "state"); value {
		case "checking", "present", "installed", "unconfirmed":
			return value
		}
	}
	return ""
}

// Only a completed installation can ask macOS for consent. A failed trust
// operation does not invalidate an otherwise healthy local installation.
func (m *macStation) checkInstalledCA(ctx context.Context, hash string) string {
	if _, err := os.Lstat(filepath.Join(m.root, macCAFile)); errors.Is(err, os.ErrNotExist) {
		return ""
	}
	// An explicit same-version repair can race the previous upgrade's
	// native prompt. Reuse its status rather than asking twice.
	lock, err := stationowner.AcquireFile(filepath.Join(m.dir, "https-root.lock"))
	if errors.Is(err, stationowner.ErrBusy) && m.caStatus(hash) == "checking" {
		return "checking"
	}
	if err != nil {
		return "unconfirmed"
	}
	defer lock.Close()
	current, err := m.load()
	if err != nil || current.Operation != "" || current.Pending.Hash != "" || hash == "" || current.Current.Hash != hash {
		return "unconfirmed"
	}
	save := func(state string) string { return m.saveCAStatus(hash, state) }
	der, err := macRootCA(m.root, hash)
	if err != nil || len(der) == 0 {
		return save("unconfirmed")
	}
	save("checking")
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return save(installMacCA(ctx, filepath.Dir(m.apps), m.dir, der, m.security))
}
