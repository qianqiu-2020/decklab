//go:build arm64 && decklab_registry_slice

package stationupdate

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func macTestCA(t *testing.T, ca bool, expires time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Example test root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: expires, IsCA: ca, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestMacCertificateImport(t *testing.T) {
	der := macTestCA(t, true, time.Now().Add(time.Hour))
	for _, test := range []struct {
		name, want string
		adds       int
	}{
		{"stored-only", "untrusted", 0}, {"added-only", "unconfirmed", 1},
		{"verify-unavailable", "unconfirmed", 0},
		{"present", "present", 0}, {"missing", "installed", 1}, {"denied", "unconfirmed", 1},
		{"lookup", "unconfirmed", 0}, {"lost", "unconfirmed", 1}, {"unverified", "unconfirmed", 1},
		{"absent-login", "unconfirmed", 0}, {"cancel", "unconfirmed", 0}, {"leaf", "unconfirmed", 0},
		{"expired", "unconfirmed", 0}, {"malformed", "unconfirmed", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, tmp := t.TempDir(), t.TempDir()
			key := "Library/Keychains/login.keychain-db"
			if test.name != "absent-login" {
				macFile(t, home, key, []byte("fixture"), 0600)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			source := der
			switch test.name {
			case "cancel":
				cancel()
			case "leaf":
				source = macTestCA(t, false, time.Now().Add(time.Hour))
			case "expired":
				source = macTestCA(t, true, time.Now().Add(-time.Minute))
			case "malformed":
				source = append(bytes.Clone(der), der...)
			}
			var path string
			adds := 0
			lookup := 0
			security := func(ctx context.Context, args ...string) ([]byte, error) {
				if args[0] == "find-certificate" {
					lookup++
					if test.name == "lookup" {
						return nil, os.ErrPermission
					}
					if test.name == "present" || test.name == "stored-only" || test.name == "verify-unavailable" ||
						adds > 0 && test.name != "unverified" && test.name != "denied" {
						return []byte("SHA-256 hash: " + strings.ToUpper(digest(der)) + "\n"), nil
					}
					return []byte("SHA-256 hash: " + strings.Repeat("A", 64) + "\n"), nil
				}
				path = args[len(args)-1]
				if args[0] == "verify-cert" {
					if !slices.Equal(args[:len(args)-1], []string{"verify-cert", "-q", "-L", "-l", "-p", "ssl", "-c"}) {
						t.Fatal("SSL check must use local trust and no explicit anchor", args)
					}
					if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, der) || filepath.Dir(filepath.Dir(path)) != tmp {
						t.Fatal("check did not use the verified private copy")
					}
					if test.name == "stored-only" || test.name == "added-only" {
						return nil, errMacCAUntrusted
					}
					if test.name == "verify-unavailable" {
						return nil, os.ErrPermission
					}
					return nil, nil
				}
				adds++
				if !slices.Equal(args[:len(args)-1], []string{"add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", filepath.Join(home, key)}) {
					t.Fatalf("incorrect trust scope: %q", args)
				}
				if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, der) || filepath.Dir(filepath.Dir(path)) != tmp {
					t.Fatal("not the pinned private copy")
				}
				if test.name == "lost" || test.name == "denied" {
					return nil, errors.New("cancelled")
				}
				return nil, nil
			}
			got := checkMacCA(ctx, home, tmp, source, security, true)
			if got != test.want || adds != test.adds || adds > 0 && lookup != 2 {
				t.Fatal(got, adds, lookup)
			}
			if path != "" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Error("temporary certificate remains")
				}
			}
		})
	}
}

func TestMacCACheckCommand(t *testing.T) {
	h := newMacHarness(t)
	macFile(t, filepath.Dir(h.apps), "Library/Keychains/login.keychain-db", []byte("fixture"), 0600)
	der := macTestCA(t, true, time.Now().Add(time.Hour))
	present, trusted, adds := false, false, 0
	h.security = func(ctx context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "find-certificate":
			if present {
				return []byte("SHA-256 hash: " + digest(der)), nil
			}
		case "add-trusted-cert":
			adds++
			if adds == 1 {
				return nil, os.ErrPermission
			}
			present = true
		case "verify-cert":
			if !trusted {
				return nil, errMacCAUntrusted
			}
		default:
			t.Fatal("unexpected security command", args[0])
		}
		return nil, nil
	}
	source := macInternalCAFixture(t, "1.0.0", der)
	h.commandOK(true, source, "install")
	hash := get(h.expectCA("1.0.0", "unconfirmed"), "manifest_sha256")
	starts := h.starts
	check := func(want, pin string, prompts int, flags ...string) {
		t.Helper()
		var out bytes.Buffer
		args := append([]string{"service", "check-https"}, flags...)
		addr, open, err := h.command(t.Context(), h.root, args, strings.NewReader(""), &out)
		result := decode(out.Bytes())
		if err != nil || open || addr != "" || get(result, "manifest_sha256") != hash ||
			get(result, "state") != want || result["repair_sha256"] != pin ||
			adds != prompts || h.starts != starts {
			t.Fatal(args, err, result, adds, h.starts)
		}
		h.expectCA("1.0.0", want)
	}
	const install = "--install-missing"
	if _, err := h.call(source, "", "service", "check-https", install); err == nil {
		t.Fatal("portable command modified the installed keychain")
	}
	if _, err := h.call(h.root, "", "service", "check-https", "--force"); err == nil {
		t.Fatal("unknown flag accepted")
	}
	check("unconfirmed", "", 1)
	check("unconfirmed", "", 2, install) // only the certificate was stored
	check("untrusted", digest(der), 2, install)
	trusted = true // native approval in the GUI, then only recheck
	check("present", "", 2)
	check("present", "", 2, install)
	// A stale or absent receipt must not hide the menu for this edition.
	if err := os.Remove(filepath.Join(h.dir, "https-root.json")); err != nil {
		t.Fatal(err)
	}
	h.expectCA("1.0.0", "unconfirmed")
	check("present", "", 2)
	h.saveCAStatus(hash, "checking")
	stale := time.Now().Add(-macCACheckTimeout - time.Minute)
	if err := os.Chtimes(filepath.Join(h.dir, "https-root.json"), stale, stale); err != nil {
		t.Fatal(err)
	}
	h.expectCA("1.0.0", "unconfirmed")
	check("present", "", 2)
	if err := os.Remove(filepath.Join(h.root, macCAFile)); err != nil {
		t.Fatal(err)
	}
	check("unconfirmed", "", 2, install)
	macFile(t, h.root, macCAFile, []byte("changed"), 0600)
	check("unconfirmed", "", 2, install)
}

func macInternalCAFixture(t *testing.T, version string, der []byte) string {
	t.Helper()
	return macTeamFixture(t, version, func(dir string) {
		record := installationRecord(dir)
		record["offline_updates"] = true
		data, _ := json.Marshal(record)
		macFile(t, dir, "installation.json", data, 0600)
		macFile(t, dir, "release-edition.txt", []byte("internal\n"), 0600)
		if der != nil {
			macFile(t, dir, macCAFile, der, 0600)
		}
	})
}

func (h *macHarness) expectCA(version, status string) object {
	h.t.Helper()
	for deadline := time.Now().Add(3 * time.Second); h.statusRow()["https_root_ca"] == "checking" && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	row := h.expect(version, true)
	if got := get(row, "https_root_ca"); got != status {
		h.t.Fatalf("HTTPS root status: got %q, want %q", got, status)
	}
	return row
}

func TestMacCALegacyUpgradeAndRepair(t *testing.T) {
	h := newMacHarness(t)
	macFile(t, filepath.Dir(h.apps), "Library/Keychains/login.keychain-db", []byte("fixture"), 0600)
	der := macTestCA(t, true, time.Now().Add(time.Hour))
	var adds, reads atomic.Int32
	h.security = func(ctx context.Context, args ...string) ([]byte, error) {
		if args[0] == "find-certificate" {
			reads.Add(1)
			if adds.Load() == 2 {
				return []byte("SHA-256 hash: " + digest(der)), nil
			}
			return nil, nil
		}
		if args[0] == "verify-cert" {
			return nil, nil
		}
		if adds.Add(1) == 1 {
			// A second request at the native prompt must only observe it.
			state, err := h.load()
			if err != nil || h.checkInstalledCA(ctx, state.Current.Hash) != "checking" {
				t.Error("concurrent repair did not reuse the pending check", err)
			}
			return nil, os.ErrPermission
		}
		return nil, nil
	}
	h.commandOK(true, macInternalCAFixture(t, "1.0.0", nil), "install")
	old := get(h.expectCA("1.0.0", ""), "manifest_sha256")
	if reads.Load() != 0 {
		t.Fatal("legacy installer touched the keychain")
	}
	next := macInternalCAFixture(t, "1.0.1", der)
	h.commandOK(true, h.root, h.writeZip(next)...)
	h.expectCA("1.0.1", "unconfirmed")
	if adds.Load() != 1 || reads.Load() != 2 {
		t.Fatal("duplicate prompt or missing readback", adds.Load(), reads.Load())
	}
	starts := h.starts
	h.commandOK(true, next, "install")
	h.expectCA("1.0.1", "installed")
	if adds.Load() != 2 || reads.Load() != 4 || h.starts != starts {
		t.Fatal("repair must not restart a running station", adds.Load(), reads.Load(), h.starts)
	}
	h.commandOK(true, h.root, "rollback", "--to", old)
	h.expectCA("1.0.0", "")
	if adds.Load() != 2 || reads.Load() != 4 {
		t.Error("rollback touched the keychain")
	}
	// A new installation of the same archive after rollback is a fresh
	// request. Its manifest matches the retained copy, but its slot differs.
	h.commandOK(true, h.root, h.writeZip(next)...)
	h.expectCA("1.0.1", "present")
	if adds.Load() != 2 || reads.Load() != 5 {
		t.Error("a new upgrade after rollback skipped the keychain check", adds.Load(), reads.Load())
	}
}

func TestMacCAInstallAndUpgrade(t *testing.T) {
	h := newMacHarness(t)
	macFile(t, filepath.Dir(h.apps), "Library/Keychains/login.keychain-db", []byte("fixture"), 0600)
	der := macTestCA(t, true, time.Now().Add(time.Hour))
	var imports, queries atomic.Int32
	h.security = func(ctx context.Context, args ...string) ([]byte, error) {
		if args[0] == "find-certificate" {
			queries.Add(1)
			if imports.Load() != 0 {
				return []byte("SHA-256 hash: " + digest(der) + "\n"), nil
			}
			return nil, nil
		}
		if args[0] == "verify-cert" {
			return nil, nil
		}
		imports.Add(1)
		return nil, nil
	}
	first := macInternalCAFixture(t, "1.0.0", der)
	if _, _, err := h.command(t.Context(), first, []string{"install", "--confirm"}, strings.NewReader("n\n"), new(bytes.Buffer)); err != nil || queries.Load() != 0 {
		t.Fatal("cancelled install", err)
	}
	h.commandOK(true, first, "install")
	if got := h.expect("1.0.0", true)["https_root_ca"]; got != "installed" || imports.Load() != 1 || queries.Load() != 2 {
		t.Fatal(got, imports.Load(), queries.Load())
	}
	h.commandOK(false, h.root, "service", "stop")
	h.commandOK(true, h.root, "service", "start")
	if queries.Load() != 2 {
		t.Fatal("station restart requested trust")
	}
	h.commandOK(true, h.root, h.writeZip(macInternalCAFixture(t, "1.0.1", der))...)
	row := h.expectCA("1.0.1", "present")
	if imports.Load() != 1 || queries.Load() != 3 {
		t.Fatal(row["https_root_ca"], imports.Load(), queries.Load())
	}
	hash := get(row, "manifest_sha256")
	if got := h.checkInstalledCA(t.Context(), strings.Repeat("1", 64)); got != "unconfirmed" {
		t.Fatal("wrong manifest accepted")
	}
	macFile(t, h.root, macCAFile, macTestCA(t, true, time.Now().Add(time.Hour)), 0600)
	if got := h.checkInstalledCA(t.Context(), hash); got != "unconfirmed" || queries.Load() != 3 {
		t.Fatal("substituted certificate accepted", got)
	}
}
