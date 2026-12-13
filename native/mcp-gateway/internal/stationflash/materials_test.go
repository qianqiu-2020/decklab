package stationflash

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func TestLoaderTrainingAndReuse(t *testing.T) {
	base := t.TempDir()
	dir := t.TempDir()
	work := filepath.Join(base, "cache", "plan-01234567")
	if e := os.MkdirAll(work, 0700); e != nil {
		t.Fatal(e)
	}
	d := Document{"port_path": []int{1, 3}}
	image := make([]byte, 0x1000+trainingSize)
	copy(image[0xfe0:], "AIHD")
	binary.LittleEndian.PutUint64(image[0xff0:], trainingSize)
	sum := checksum(image)
	file := func(k string, b []byte) Document {
		if e := os.WriteFile(filepath.Join(dir, k), b, 0600); e != nil {
			t.Fatal(e)
		}
		return Document{"file": k, "sha256": checksum(b)}
	}
	first := file("fsbl", image)
	first["training_slots"] = Document{"lpddr4x": Document{"offset": 4096, "size": trainingSize}}
	pair := Document{"protocol": K3RAM, "fsbl": first, "uboot": file("uboot", []byte("normal")), "usb2_uboot": file("compat", []byte("special"))}
	spec := Document{"version": 1, "families": Document{"k3": pair}}
	load := func() *Materials {
		b, _ := json.Marshal(spec)
		file("manifest.json", b)
		m, e := LoadMaterials(filepath.Join(dir, "manifest.json"))
		if e != nil {
			t.Fatal(e)
		}
		return m
	}
	m := load()
	if !m.Installed("k3", "identity", false) || m.Installed("k1", "nor", false) || m.FSBLDigest() != sum {
		t.Fatal("wrong materials")
	}
	b := make([]byte, trainingSize)
	binary.LittleEndian.PutUint32(b, 0x54524444)
	binary.LittleEndian.PutUint32(b[4:], crc32.ChecksumIEEE(b[8:]))
	cache := new(TrainingCache)
	put := func(sn string) error {
		return cache.Record(base, d, sum, Document{"identity": Document{"eeprom-serial": sn}, "data": base64.StdEncoding.EncodeToString(b)})
	}
	if put("board1") != nil || put("board2") != nil {
		t.Fatal("record rejected")
	}
	tr := cache.Find(base, d, sum)
	if tr == nil || tr.Serial != "board2" || cache.Find(base, d, checksum(b)) != nil {
		t.Fatal("stale reuse")
	}
	out, e := m.Stage(t.Context(), base, work, "k3", "nor", false, tr)
	if e != nil || out["trained_for"] != "board2" || sub(out, "fsbl")["sha256"] == sum {
		t.Fatal("expected training", e)
	}
	got, e := os.ReadFile(str(sub(out, "fsbl"), "path"))
	if e != nil || checksum(got[4096:]) != checksum(b) || binary.LittleEndian.Uint32(got[0xffc:]) != crc32.ChecksumIEEE(b) {
		t.Fatal("bad training checksum")
	}
	stock, e := os.ReadFile(filepath.Join(dir, "fsbl"))
	if e != nil || checksum(stock) != sum {
		t.Fatal("modified installed FSBL")
	}
	out, e = m.Stage(t.Context(), base, work, "k3", "identity", false, tr)
	if e != nil || out["trained_for"] != nil || sub(out, "fsbl")["sha256"] != sum || sub(out, "uboot")["sha256"] != checksum([]byte("special")) {
		t.Fatal("identity must be untrained", e)
	}
	b[32]++
	if put("board3") == nil {
		t.Fatal("accepted corrupted training")
	}
	if e = cache.Forget(base, d); e != nil || cache.Find(base, d, sum) != nil {
		t.Fatal("old training retained", e)
	}
	if e = os.WriteFile(str(sub(out, "uboot"), "path"), []byte("replacement"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = m.Stage(t.Context(), base, work, "k3", "identity", false, nil); e == nil {
		t.Fatal("tampered cache reused")
	}
	first["file"] = "../outside"
	if _, e = load().Stage(t.Context(), base, work, "k3", "nor", false, nil); e == nil {
		t.Fatal("escaped bundle")
	}
	first["file"] = "fsbl"
	first["command"] = "ignored"
	if _, e = load().Stage(t.Context(), base, work, "k3", "nor", false, nil); e == nil {
		t.Fatal("unexpected key")
	}
}
