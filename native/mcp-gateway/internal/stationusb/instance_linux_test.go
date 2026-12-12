package stationusb

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnumeration(t *testing.T) {
	root := t.TempDir()
	path := "1-3.4"
	dir := filepath.Join(root, path)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]string{"devnum": "5", "idVendor": "1234", "idProduct": "5678", "speed": "5000"} {
		if err := os.WriteFile(filepath.Join(dir, field), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	gen, speed := instance(root, path)
	if !gen.Known() || speed != 5000 || gen.Product != 0x5678 {
		t.Fatal(gen, speed)
	}
	if err := os.WriteFile(filepath.Join(dir, "devnum"), []byte("7"), 0600); err != nil {
		t.Fatal(err)
	}
	if next, _ := instance(root, path); next == gen || next.Key() == gen.Key() {
		t.Fatal("reused instance")
	}
	if id, _ := instance(root, "../"+path); id.Known() {
		t.Fatal("invalid path")
	}
}
