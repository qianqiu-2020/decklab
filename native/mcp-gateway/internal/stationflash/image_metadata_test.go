package stationflash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The executor expects the station to pass physical workspace paths,
// even if the host's default temporary directory starts with a symlink.
func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPreparedPackageDetails(t *testing.T) {
	base := physicalTempDir(t)
	dir := filepath.Join(base, "images", strings.Repeat("b", 64))
	root := filepath.Join(dir, "package")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	emit := func(name, content string) Document {
		path := filepath.Join(root, name)
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(path, []byte(content), 0600); e != nil {
			t.Fatal(e)
		}
		return Document{"name": name, "size": int64(len(content)), "sha256": checksum([]byte(content))}
	}
	disk := emit("raw.img", "sample")
	desc := emit("partition.json", `{"partitions":[{"name":"rootfs","offset":"4M","size":"-"}]}`)
	uboot := emit("factory/FSBL.bin", "sample FSBL")
	rec := emit("build-receipts/uboot_receipt.json", `{"spl_release_version":23,"components":{"fsbl":{"bytes":11,"sha256":"`+str(uboot, "sha256")+`"}}}`)
	part := Document{"name": "rootfs", "payload": "raw.img.gz"}
	files := []any{desc, disk, emit("fastboot.yaml", `{"support":["k1pro","k1x"]}`), emit("firmware-bundle.json", `{"scope":"k1_nor_firmware_flash_bundle"}`), uboot, rec}
	doc := Document{"root_path": root, "files": files, "catalogue": []any{Document{"name": "partition.json", "partitions": []any{part}}}, "expanded_files": Document{"raw.img.gz": "raw.img"}}
	var delivered int
	run := func() error {
		return PreparedMetadata(t.Context(), base, dir, doc, func(d Document) error { delivered++; return nil })
	}
	for range 2 {
		if e := run(); e != nil {
			t.Fatal(e)
		}
		if part["remaining"] != true || part["size"] != nil || part["offset"] != uint64(4<<20) || part["sha256"] != disk["sha256"] || doc["layout_version"] != 2 {
			t.Fatal(part)
		}
		if f := doc["chip_families"].([]any); len(f) != 1 || f[0] != "k1" {
			t.Fatal(f)
		}
		if doc["firmware_versions"].([]any)[0].(Document)["version"] != int64(23) {
			t.Fatal(doc["firmware_versions"])
		}
	}
	if delivered != 1 {
		t.Fatal("cache missed")
	}
	rec["sha256"] = checksum([]byte("changed"))
	if e := run(); e == nil {
		t.Fatal("altered firmware component receipt")
	}
	files[5] = emit("build-receipts/uboot_receipt.json", `{"spl_release_version":23,"components":{"fsbl":{"bytes":10,"sha256":"`+str(uboot, "sha256")+`"}}}`)
	if e := run(); e != nil || doc["firmware_versions"].([]any)[0].(Document)["version"] != nil {
		t.Fatal(e)
	}
	files[3] = emit("firmware-bundle.json", `{"scope":"k3_nor_firmware_flash_bundle","ec_included":true}`)
	if e := run(); e == nil {
		t.Fatal("missing EC record")
	}
	files[3] = emit("firmware-bundle.json", `{"scope":"k1_nor_firmware_flash_bundle"}`)
	if e := os.WriteFile(filepath.Join(root, "partition.json"), []byte("changed"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := run(); e == nil {
		t.Fatal("accepted changed table")
	}
	for _, value := range []any{"4m", "100Ti", "-1", "999999999999999999G", 3.5, nil} {
		if sizeBytes(value) != nil {
			t.Fatal(value)
		}
	}
	if sizeBytes(json.Number("10")) != uint64(10) {
		t.Fatal("numeric geometry")
	}
}
