package stationflash

import (
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"testing"
)

func inventorySample() Document {
	return Document{"ok": true, "storages": []any{Document{"size": int64(64 << 30), "sector_size": 512, "id": "nvme:0", "partitions": []any{Document{"name": "rootfs", "offset": int64(8 << 30), "size": 8 << 20}}}}, "priority_source": "eeprom:SSD", "default_storage": "nvme:0"}
}
func TestInventoryExtents(t *testing.T) {
	f, e := os.Open("../../../../tests/fixtures/os-disk.img.gz")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	g, e := gzip.NewReader(f)
	if e != nil {
		t.Fatal(e)
	}
	defer g.Close()
	b, e := io.ReadAll(g)
	if e != nil {
		t.Fatal(e)
	}
	root := b[6<<20 : 14<<20]
	var got int64
	events := 0
	fetch := func(q Document) (Document, error) {
		off := q["offset"].(int64) - 8<<30
		n := q["size"].(int64)
		if q["storage_id"] != "nvme:0" || off < 0 || off+n > int64(len(root)) || n > 64<<10 {
			t.Fatalf("unexpected read %#v", q)
		}
		got += n
		q["ok"], q["data_b64"] = true, base64.StdEncoding.EncodeToString(root[off:off+n])
		return q, nil
	}
	doc, e := Inventory(inventorySample(), fetch, func(item Document) error {
		events++
		if item["done"] != got || item["total"] != metaLimit {
			t.Fatal(item)
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	disks := doc["storages"].([]Document)
	if got == 0 || got >= 1<<20 || doc["metadata_bytes_read"] != got || events != 1 || disks[0]["partitions"].([]Document)[0]["content"].(Document)["version"] != "Bianbu 2.3.5 · 20260908194336" {
		t.Fatal(doc)
	}
	if PriorityDisk(disks, "eeprom:SSD") != "nvme:0" || PriorityDisk(disks, "eeprom:MMC") != "" || PriorityDisk(append(disks, Document{"id": "nvme:1", "size": 4096}), "eeprom:SSD") != "" {
		t.Fatal("ambiguous storage")
	}
	doc, e = Inventory(inventorySample(), nil, nil)
	if e != nil || doc["metadata_bytes_read"] != int64(0) {
		t.Fatal(doc, e)
	}
}
func TestInventoryRejectsChangedRead(t *testing.T) {
	for _, kind := range []string{"identity", "offset", "short", "length", "disconnect", "invalid", "capacity"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			_, e := Inventory(inventorySample(), func(q Document) (Document, error) {
				calls++
				q["ok"] = true
				q["data_b64"] = base64.StdEncoding.EncodeToString(make([]byte, metaPage))
				switch kind {
				case "identity":
					q["storage_id"] = "mmc:0"
				case "offset":
					q["offset"] = 0
				case "length":
					q["size"] = 10
				case "short":
					q["data_b64"] = ""
				case "invalid":
					q["data_b64"] = "!" + q["data_b64"].(string)[1:]
				case "disconnect":
					return nil, errors.New("disconnected")
				case "capacity":
					q["storage_size"] = 4096
				}
				return q, nil
			}, nil)
			if e == nil || calls != 1 {
				t.Fatalf("error %v, reads %d", e, calls)
			}
		})
	}
}
func TestInventoryValidateAllFirst(t *testing.T) {
	for _, kind := range []string{"overlap", "duplicate", "bad-id", "unknown", "zero", "out-of-bounds"} {
		d := inventorySample()
		disks := d["storages"].([]any)
		disk := disks[0].(Document)
		p := disk["partitions"].([]any)
		switch kind {
		case "overlap":
			disk["partitions"] = append(p, p[0])
		case "duplicate":
			d["storages"] = append(disks, disk)
		case "bad-id":
			disk["id"] = "nvm"
		case "unknown":
			d["default_storage"] = "usb:1"
		case "zero":
			disk["size"] = 0
		case "out-of-bounds":
			p[0].(Document)["size"] = int64(64 << 30)
		}
		if _, e := Inventory(d, func(q Document) (Document, error) { t.Fatal("unexpected read", kind); return nil, nil }, nil); e == nil {
			t.Fatal(kind)
		}
	}
}

func TestAutoSystemDisk(t *testing.T) {
	disk := func(id string, verified bool) Document {
		return Document{"id": id, "capacity_verified": verified, "size": 32 << 20, "sector_size": 512, "partitions": []any{}}
	}
	ssd, ufs := disk("nvme:0", true), disk("scsi:0", true)
	for _, tc := range []struct {
		name, source, def, want, why string
		disks                        []any
	}{
		{"ssd second", "eeprom:SSD", "nvme:0", "nvme:0", "eeprom:SSD", []any{ufs, ssd}},
		{"ufs second", "eeprom:UFS", "scsi:0", "scsi:0", "eeprom:UFS", []any{ssd, ufs}},
		{"mmc", "eeprom:MMC", "mmc:1", "mmc:1", "eeprom:MMC", []any{disk("mmc:1", true), ufs}},
		{"usb", "eeprom:USB", "usb:2", "usb:2", "eeprom:USB", []any{disk("usb:2", true), ssd}},
		{"single", "ram-policy", "scsi:0", "scsi:0", "single", []any{ufs}},
		{"single without eeprom", "eeprom-unavailable", "nvme:0", "nvme:0", "single", []any{ssd}},
		{"different single disk", "eeprom:SSD", "scsi:0", "", "", []any{ufs}},
		{"unavailable", "eeprom-unavailable", "nvme:0", "", "", []any{ssd, ufs}},
		{"multiple ssds", "eeprom:SSD", "nvme:0", "", "", []any{ssd, disk("nvme:1", true)}},
		{"default conflicts", "eeprom:UFS", "nvme:0", "", "", []any{ssd, ufs}},
		{"missing default", "eeprom:UFS", "", "", "", []any{ssd, ufs}},
		{"unknown priority", "eeprom:OTHER", "nvme:0", "", "", []any{ssd}},
		{"unverified capacity", "eeprom:UFS", "scsi:0", "", "", []any{disk("scsi:0", false), ssd}},
		{"empty", "ram-policy", "", "", "", []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv, err := Inventory(Document{"ok": true, "default_storage": tc.def, "priority_source": tc.source, "storages": tc.disks}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, why, err := AutoSystemDisk(inv)
			if got != tc.want || why != tc.why || (err != nil) != (tc.want == "") {
				t.Fatalf("disk %q source %q err %v", got, why, err)
			}
		})
	}
}
