//go:build decklab_registry_slice

package stationcore

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/crypto/ssh"
)

// Only the collector reads this file. Neither the board nor a task request
// supplies key material. Empty pins mark a pending, unusable identity so a
// lost write receipt can still be reconciled with exactly the same key.
type boardKey struct {
	Serial string `json:"serial"`
	User   string `json:"user"`
	Seed   []byte `json:"seed"`
	Pins   string `json:"host_keys,omitempty"`
	// Older records with pins are verified and default to restoring. A
	// first-time setup which never passed verification is not eligible.
	DisableRestore bool              `json:"disable_auto_restore,omitempty"`
	VerifiedBefore bool              `json:"verified_before,omitempty"`
	BootID         string            `json:"verified_boot_id,omitempty"`
	Restore        *keyRestoreResult `json:"restore,omitempty"`
}

func newBoardKey(serial, user string) *boardKey {
	key := &boardKey{Serial: serial, User: user, Seed: make([]byte, ed25519.SeedSize)}
	rand.Read(key.Seed)
	return key
}

func (k *boardKey) signer() ssh.Signer {
	// The seed length and Ed25519 key type are fixed by generation / load.
	signer, _ := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(k.Seed))
	return signer
}

func (k *boardKey) fingerprint() string {
	if k == nil {
		return ""
	}
	return ssh.FingerprintSHA256(k.signer().PublicKey())
}

func (k *boardKey) login(address string) stationadb.SSHOptions {
	return stationadb.SSHOptions{User: k.User, Address: address, Port: 22, LoginSource: "key", Signer: k.signer(), HostKeys: k.Pins}
}

func (s *Station) boardKeyPath(serial string, create bool) (string, error) {
	dir := filepath.Join(s.config.Base, "ssh-keys")
	if create {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return "", stationowner.ErrSettings
	}
	digest := sha256.Sum256([]byte(serial))
	return filepath.Join(dir, hex.EncodeToString(digest[:])+".json"), nil
}

func (s *Station) readBoardKey(serial string) (*boardKey, error) {
	path, err := s.boardKeyPath(serial, false)
	var raw []byte
	if err == nil {
		raw, err = stationowner.ReadPrivate(path, 16384)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var key boardKey
	if err != nil || json.Unmarshal(raw, &key) != nil || key.Serial != serial ||
		!stationtask.SSHKeyUser(key.User) || len(key.Seed) != ed25519.SeedSize ||
		key.Pins != stationadb.HostKeyPins(key.Pins) || key.BootID != "" && !stationadb.ValidBoot(key.BootID) {
		return nil, problem(409, stationtask.SSHKeyStorageError)
	}
	return &key, nil
}

// The board task holds the exclusive board and connection reservation.
// Publish a single complete record under that same ownership.
func (j *job) writeBoardKey(key *boardKey) error {
	path, err := j.s.boardKeyPath(j.target.serial(), true)
	if err == nil {
		var raw []byte
		raw, err = json.Marshal(key)
		if err == nil {
			err = stationowner.ReplacePrivate(path, raw, j.terminalCheck)
		}
	}
	if err != nil {
		return problem(409, stationtask.SSHKeyStorageError)
	}
	return nil
}

func (j *job) deleteBoardKey(key *boardKey) error {
	current, err := j.s.readBoardKey(j.target.serial())
	if err != nil || current.fingerprint() != key.fingerprint() || j.terminalCheck() != nil {
		return problem(409, stationtask.SSHKeyStorageError)
	}
	path, err := j.s.boardKeyPath(key.Serial, false)
	if err != nil || os.Remove(path) != nil {
		return problem(409, stationtask.SSHKeyStorageError)
	}
	return nil
}
