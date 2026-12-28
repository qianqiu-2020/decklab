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
const macCACheckTimeout = 5 * time.Minute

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

var errMacCAUntrusted = errors.New("local SSL trust was rejected")

func macSecurityCommand(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "/usr/bin/security", args...).Output()
	// A failed launch, interrupted verifier or unsupported invocation is
	// not evidence that a stored certificate should be offered for repair.
	if exit, ok := err.(*exec.ExitError); ok && args[0] == "verify-cert" && exit.ExitCode() == 1 {
		return nil, errMacCAUntrusted
	}
	return out, err
}

// Keychain storage and SSL trust are separate operations. In particular the
// first can succeed before a native confirmation is cancelled. Never overwrite
// an existing item here; it may have specific constraints or an explicit deny.
func checkMacCA(ctx context.Context, home, dir string, der []byte, security macSecurity, installMissing bool) string {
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
	present, err := find()
	if err != nil || !present && !installMissing {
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
	// Use the local SSL policy without network fetches or an explicit anchor.
	// The browser independently verifies the leaf, hostname and station proof.
	verify := func() error {
		_, err := security(ctx, "verify-cert", "-q", "-L", "-l", "-p", "ssl", "-c", path)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if present {
		if err = verify(); err == nil {
			return "present"
		}
		if errors.Is(err, errMacCAUntrusted) {
			return "untrusted"
		}
		return "unconfirmed"
	}
	keychain := filepath.Join(home, "Library/Keychains/login.keychain-db")
	if info, err := os.Lstat(keychain); err != nil || !info.Mode().IsRegular() {
		return "unconfirmed"
	}
	_, err = security(ctx, "add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", keychain, path)
	// A cancelled prompt, timeout or lost reply is never retried. Read the
	// original keychain item once before reporting the outcome.
	present, check := find()
	if err != nil || check != nil || !present || verify() != nil {
		return "unconfirmed"
	}
	return "installed"
}

func (m *macStation) saveCAStatus(hash, state string) string {
	_ = write(filepath.Join(m.dir, "https-root.json"), object{"manifest": hash, "state": state})
	return state
}

func (m *macStation) caStatus(hash string) string {
	path := filepath.Join(m.dir, "https-root.json")
	status := readObject(path, 1024)
	if get(status, "manifest") == hash {
		switch value := get(status, "state"); value {
		case "checking":
			// A quit or power loss can leave an unfinished check on disk.
			if info, err := os.Lstat(path); err != nil || time.Since(info.ModTime()) > macCACheckTimeout {
				return "unconfirmed"
			}
			return value
		case "present", "installed", "unconfirmed", "untrusted":
			return value
		}
	}
	// Losing the last check (for example after rollback) must not remove
	// the retry action. The command verifies the manifest before any use.
	if file, err := os.Lstat(filepath.Join(m.root, macCAFile)); err == nil && file.Mode().IsRegular() {
		return "unconfirmed"
	}
	return ""
}

// Only a completed installation can ask macOS for consent. A failed trust
// operation does not invalidate an otherwise healthy local installation.
func (m *macStation) checkInstalledCA(ctx context.Context, hash string) string {
	state, _ := m.inspectCA(ctx, hash, true)
	return state
}

// Only a matched, previously stored root can be offered for an explicit
// current-user repair in the GUI. An inconclusive import must not reprompt.
func (m *macStation) inspectCA(ctx context.Context, hash string, installMissing bool) (string, string) {
	// An explicit same-version repair can race the previous upgrade's
	// native prompt. Reuse its status rather than asking twice.
	lock, err := stationowner.AcquireFile(filepath.Join(m.dir, "https-root.lock"))
	if errors.Is(err, stationowner.ErrBusy) && m.caStatus(hash) == "checking" {
		return "checking", ""
	}
	if err != nil {
		return "unconfirmed", ""
	}
	defer lock.Close()
	current, err := m.load()
	if err != nil || current.Operation != "" || current.Pending.Hash != "" || hash == "" || current.Current.Hash != hash {
		return "unconfirmed", ""
	}
	save := func(state string) string { return m.saveCAStatus(hash, state) }
	der, err := macRootCA(m.root, hash)
	if err == nil && der == nil {
		// A community or legacy manifest declares no CA. A declared but
		// missing resource instead invalidates a previous success below.
		return "", ""
	}
	if err != nil || len(der) == 0 {
		return save("unconfirmed"), ""
	}
	save("checking")
	ctx, cancel := context.WithTimeout(ctx, macCACheckTimeout)
	defer cancel()
	state := save(checkMacCA(ctx, filepath.Dir(m.apps), m.dir, der, m.security, installMissing))
	if state == "untrusted" {
		return state, digest(der)
	}
	return state, ""
}
