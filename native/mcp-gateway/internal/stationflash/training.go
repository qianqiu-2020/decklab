package stationflash

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

type Training struct {
	Port     string `json:"port"`
	Serial   string `json:"board_serial"`
	FSBL     string `json:"fsbl_sha256"`
	Captured int64  `json:"captured_at"`
	Data     string `json:"data"`
}

const trainingSize = 0x9800

var serialPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (t *Training) decode() ([]byte, bool) {
	if t == nil || !serialPattern.MatchString(t.Serial) || t.Port == "" || !digestRE.MatchString(t.FSBL) || len(t.Data) != base64.StdEncoding.EncodedLen(trainingSize) {
		return nil, false
	}
	b, e := base64.StdEncoding.Strict().DecodeString(t.Data)
	u := binary.LittleEndian.Uint32
	if e != nil || len(b) != trainingSize || u(b) != 0x54524444 || u(b[4:]) != crc32.ChecksumIEEE(b[8:]) || u(b[28:]) > 1 {
		return nil, false
	}
	return b, true
}

// Modify only the staged copy and only at the reserved slot declared in
// the manifest for this FSBL and memory type.
func (t *Training) embed(b []byte, slots Document) error {
	data, ok := t.decode()
	if !ok || len(b) < 4096 || string(b[0xfe0:0xfe4]) != "AIHD" {
		return badLoader
	}
	kind := []string{"lpddr4x", "lpddr5"}[binary.LittleEndian.Uint32(data[28:])]
	var slot struct{ Offset, Size int }
	raw, _ := json.Marshal(slots[kind])
	// AIHD stores the payload length in its first uint64. The CRC excludes
	// both the 4 KiB header and any alignment padding after the payload.
	size := binary.LittleEndian.Uint64(b[0xfe8:0xff0])
	if json.Unmarshal(raw, &slot) != nil || slot.Size != trainingSize || slot.Offset < 4096 || size > uint64(len(b)-4096) || slot.Offset > 4096+int(size)-trainingSize {
		return badLoader
	}
	copy(b[slot.Offset:], data)
	binary.LittleEndian.PutUint32(b[0xffc:], crc32.ChecksumIEEE(b[4096:4096+size]))
	return nil
}

type TrainingCache struct{ mu sync.Mutex }

func trainingEntries(base string) ([]Training, error) {
	path := filepath.Join(base, "ddr-training.json")
	root, e := os.OpenRoot(base)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if _, e = root.Lstat(filepath.Base(path)); errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	raw, e := regular(root, filepath.Base(path), 5<<20)
	if e != nil {
		return nil, e
	}
	var doc struct{ Entries []Training }
	if json.Unmarshal(raw, &doc) != nil {
		return nil, badLoader
	}
	return doc.Entries, nil
}
func (c *TrainingCache) Find(base string, device Document, fsbl string) *Training {
	c.mu.Lock()
	defer c.mu.Unlock()
	port := PhysicalPort(device)
	entries, _ := trainingEntries(base)
	for i := len(entries) - 1; i >= 0; i-- {
		t := &entries[i]
		if t.Port == port && t.FSBL == fsbl {
			if _, ok := t.decode(); ok {
				return t
			}
		}
	}
	return nil
}
func (c *TrainingCache) Forget(base string, device Document) error {
	return c.replace(base, PhysicalPort(device), nil)
}
func (c *TrainingCache) Record(base string, device Document, fsbl string, doc Document) error {
	identity := sub(doc, "identity")
	sn := str(identity, "eeprom-serial")
	if sn == "" {
		sn = str(identity, "serialno")
	}
	t := &Training{PhysicalPort(device), sn, fsbl, time.Now().Unix(), str(doc, "data")}
	if _, ok := t.decode(); !ok {
		return badLoader
	}
	return c.replace(base, t.Port, t)
}
func (c *TrainingCache) replace(base, port string, record *Training) error {
	if port == "" {
		return badLoader
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, e := trainingEntries(base)
	if e != nil {
		return e
	}
	kept := entries[:0]
	for _, v := range entries {
		if v.Port != port && (record == nil || v.Serial != record.Serial) {
			kept = append(kept, v)
		}
	}
	if record != nil {
		kept = append(kept, *record)
	} else if len(kept) == len(entries) {
		return nil
	}
	if len(kept) > 64 {
		kept = kept[len(kept)-64:]
	}
	raw, e := json.Marshal(Document{"version": 1, "entries": kept})
	if e != nil {
		return e
	}
	if e = os.MkdirAll(base, 0700); e != nil {
		return e
	}
	return stationowner.ReplacePrivate(filepath.Join(base, "ddr-training.json"), raw, nil)
}
