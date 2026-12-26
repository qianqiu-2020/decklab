package stationimage

import (
	"bytes"
	"io"
	"slices"
	"testing"
)

func TestBootVolumeEntries(t *testing.T) {
	disk := fixture(t)
	size := int64(len(disk))
	partsDoc, e := Inspect(bytes.NewReader(disk), size, false, 0)
	if e != nil {
		t.Fatal(e)
	}
	seen := 0
	for _, part := range partsDoc["partitions"].([]Doc) {
		want := map[any]string{"EFI System": "EFI", "rootfs": "etc"}[part["name"]]
		if want == "" {
			continue
		}
		n := part["size"].(int64)
		source := io.NewSectionReader(bytes.NewReader(disk), part["offset"].(int64), n)
		names, e := BootVolumeEntries(source, n)
		if e != nil || !slices.Contains(names, want) {
			t.Fatalf("missing %s: %q %v", want, names, e)
		}
		if _, e = BootVolumeEntries(source, 512); e == nil {
			t.Error("read past truncated volume")
		}
		seen++
	}
	if seen != 2 {
		t.Fatal("expected FAT and ext test volumes")
	}
	if _, e = BootVolumeEntries(bytes.NewReader(disk), size); e == nil {
		t.Fatal("accepted disk instead of partition")
	}
}
