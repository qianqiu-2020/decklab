package stationflash

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationimage"
)

func TestBootImageMetadata(t *testing.T) {
	// A small FAT16 volume with just a volume label, like an unused ESP.
	volume := make([]byte, 8<<20)
	put := func(off, n int) { binary.LittleEndian.PutUint16(volume[off:], uint16(n)) }
	put(510, 0xaa55)
	put(11, 512)
	volume[13], volume[16] = 1, 1
	put(14, 1)
	put(17, 16)
	put(19, len(volume)/512)
	put(22, 64)
	root := 65 * 512
	copy(volume[43:], "ESP        ")
	copy(volume[root:], "ESP        ")
	volume[root+11] = 8
	inspect := func() Document {
		d, err := stationimage.Inspect(bytes.NewReader(volume), int64(len(volume)), true, 8<<20)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if fs := sub(inspect(), "filesystem"); fs["empty"] != true || fs["type"] != "fat16" || fs["label"] != "ESP" {
		t.Fatal(fs)
	}
	// The file name and actual version are intentionally different. A USB
	// metadata read can report the file, only the local image has the banner.
	var compressed bytes.Buffer
	z, err := gzip.NewWriterLevel(&compressed, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	// A reproducible build may contain a dateless copy before the full banner.
	const prefix = "Linux version 6.18.9 (test-builder) (gcc (test) 15.2, GNU ld 2.46) #5.4.3.2 SMP PREEMPT_DYNAMIC "
	const stamp = "Tue Jan  2 09:00:00 UTC 2024"
	if _, err = z.Write(append(make([]byte, 2<<20), prefix+"\n\x00"+prefix+stamp+"\n\x00"...)); err != nil || z.Close() != nil {
		t.Fatal("gzip fixture")
	}
	file := root + 32
	copy(volume[file:], "VMLINUZ    ")
	volume[file+12] = 8
	put(file+26, 2)
	binary.LittleEndian.PutUint32(volume[file+28:], uint32(compressed.Len()))
	for cluster := 2; (cluster-2)*512 < compressed.Len(); cluster++ {
		put(512+2*cluster, cluster+1)
	}
	put(512+2*(2+(compressed.Len()-1)/512), 0xffff)
	copy(volume[root+512:], compressed.Bytes())
	light := inspect()
	if sub(light, "filesystem")["empty"] != nil || light["version"] != nil || sub(light, "boot")["kernel_files"] == nil {
		t.Fatal(light)
	}
	payload, err := payloadInfo(Document{"kind": "partition", "path": "boot.img", "size": len(volume), "sha256": "fixture"},
		nil, "bootfs", map[string]SealedPayload{"boot.img": {File: testImageFile(t, volume), SHA256: "fixture"}})
	if err != nil || payload["version"] != "Linux 6.18.9 #5.4.3.2" || payload["kernels"] == nil {
		t.Fatal(payload, err)
	}
	kernels := payload["kernels"].([]stationimage.Doc)
	if len(kernels) != 1 || kernels[0]["release"] != "6.18.9" || kernels[0]["build"] != "#5.4.3.2" ||
		kernels[0]["build_info"] != "SMP PREEMPT_DYNAMIC "+stamp {
		t.Fatal(kernels)
	}
	if b, _ := json.Marshal(payload); bytes.Contains(b, []byte("test-builder")) || bytes.Contains(b, []byte("GNU ld")) {
		t.Fatal("unexpected builder or compiler in image metadata")
	}

	// A whole-disk image carries the same boot filesystem inside its
	// partition table rather than as a separate payload.
	disk := make([]byte, (1<<20)+len(volume))
	copy(disk[1<<20:], volume)
	binary.LittleEndian.PutUint16(disk[510:], 0xaa55)
	disk[446+4] = 0x06
	binary.LittleEndian.PutUint32(disk[446+8:], 2048)
	binary.LittleEndian.PutUint32(disk[446+12:], uint32(len(volume)/512))
	nested, err := payloadInfo(Document{"kind": "disk", "path": "disk.img", "size": len(disk), "sha256": "fixture"},
		nil, "", map[string]SealedPayload{"disk.img": {File: testImageFile(t, disk), SHA256: "fixture"}})
	if err != nil || nested["format"] != "mbr" || nested["version"] != payload["version"] {
		t.Fatal(nested, err)
	}
}

func testImageFile(t *testing.T, b []byte) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "image-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err = f.Write(b); err != nil {
		t.Fatal(err)
	}
	return f
}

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
	// Refresh a previously prepared archive with release-only kernel
	// metadata once, without rebuilding the package.
	if e := os.WriteFile(filepath.Join(dir, "image-metadata.json"), []byte(`{"metadata_version":2,"payload_metadata":[]}`), 0600); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e := run(); e != nil {
			t.Fatal(e)
		}
		if doc["metadata_version"] != MetadataVersion || part["remaining"] != true || part["size"] != nil || part["offset"] != uint64(4<<20) || part["sha256"] != disk["sha256"] || doc["layout_version"] != 2 {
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
