package stationflash

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestK1PhysicalInventory(t *testing.T) {
	for _, scenario := range []string{"mixed", "empty", "single", "unresponsive", "slot-conflict", "invalid-slot", "duplicate", "default", "unverified", "writable", "bad-source",
		"bad-media", "bad-state", "outside-rounding", "unaligned", "unsupported-bus", "missing-size", "outside-nvme"} {
		t.Run(scenario, func(t *testing.T) {
			// The MMC report rounds capacity to 0.1 GiB. The last partition can extend
			// slightly beyond this display value, unlike an exact block count.
			last := Document{"name": "rootfs", "offset": 1 << 20, "size": 32 << 30}
			mmc := Document{"id": "mmc:2", "media_type": "emmc", "read_only": true, "state": "ready", "capacity_source": "mmc-info",
				"capacity_verified": false, "size": 32 << 30, "sector_size": 512, "partitions": []any{last}}
			nvme := Document{"id": "nvme:0", "media_type": "nvme", "read_only": true, "state": "layout-unavailable", "capacity_source": "block-count",
				"capacity_verified": true, "size": 32 << 30, "sector_size": 4096, "partitions": []any{}}
			doc := Document{"inventory_scope": "physical", "read_only": true, "default_storage": "", "full_backup": false, "storages": []any{mmc, nvme}}
			want := -1
			switch scenario {
			case "mixed":
				want = 2
			case "single":
				doc["storages"], want = []any{nvme}, 1
			case "empty":
				doc["storages"], want = []any{}, 0
			case "unresponsive":
				doc["unresponsive_slots"], want = []any{"mmc:0"}, 2
			case "slot-conflict":
				doc["unresponsive_slots"] = []any{"mmc:2"}
			case "invalid-slot":
				doc["unresponsive_slots"] = []any{"nvme:2"}
			case "duplicate":
				doc["storages"] = []any{nvme, nvme}
			case "default":
				doc["default_storage"] = "nvme:0"
			case "unverified":
				nvme["capacity_verified"] = false
			case "writable":
				mmc["read_only"] = false
			case "bad-source":
				mmc["capacity_source"] = "gpt-header"
			case "bad-media":
				nvme["media_type"] = "emmc"
			case "bad-state":
				nvme["state"] = "ready"
			case "outside-rounding":
				last["offset"] = 60 << 20
			case "unaligned":
				last["size"] = 123
			case "unsupported-bus":
				nvme["id"], nvme["media_type"] = "scsi:0", "scsi"
			case "missing-size":
				delete(mmc, "size")
			case "outside-nvme":
				nvme["state"], nvme["partitions"] = "ready", []any{last}
			}
			out, err := K1PhysicalInventory(doc)
			if want < 0 {
				if err == nil || out != nil {
					t.Fatal("invalid disk list accepted", out)
				}
				return
			}
			if err != nil || out["default_storage"] != "" || len(out["storages"].([]Document)) != want {
				t.Fatal(out, err)
			}
			raw, _ := json.Marshal(out)
			if !ValidK1Inventory(raw) {
				t.Fatal(string(raw))
			}
			if scenario == "mixed" || scenario == "single" {
				for _, requested := range []string{"nvme:0", "auto", "mmc:2", "mmc:0", "scsi:0"} {
					id, err := K1SystemDisk(raw, requested)
					allowed := requested == "nvme:0" || requested == "auto" && scenario == "single"
					if (err == nil) != allowed || allowed && id != "nvme:0" {
						t.Fatalf("K1 disk %s resolved to %s: %v", requested, id, err)
					}
				}
			}
			if scenario == "unresponsive" && !strings.Contains(string(raw), `"unresponsive_slots":["mmc:0"]`) {
				t.Fatal("missing controller warning")
			}
			if want > 0 {
				out["storages"].([]Document)[0]["verify"] = true
				raw, _ = json.Marshal(out)
				if ValidK1Inventory(raw) {
					t.Fatal("journal accepted a write capability")
				}
			}
		})
	}
}

func TestK1InventoryRequiresCheckedActiveGPT(t *testing.T) {
	for _, scenario := range []string{"checked", "multiple", "physical", "nor", "unchecked", "bad-size", "empty", "overlap", "misaligned", "outside", "empty-name", "duplicate-name"} {
		t.Run(scenario, func(t *testing.T) {
			first := Document{"name": "ESP", "offset": 1 << 20, "size": 1 << 20, "target": "ignored"}
			second := Document{"name": "rootfs", "offset": 2 << 20, "size": 8 << 20}
			row := Document{"id": "active", "capacity_source": "gpt-header", "capacity_verified": false, "layout_source_digest": strings.Repeat("a", 64),
				"sector_size": 4096, "size": int64(64 << 30), "partitions": []any{second, first}}
			doc := Document{"storages": []any{row}}
			switch scenario {
			case "multiple":
				doc["storages"] = []any{row, row}
			case "physical":
				row["id"] = "mmc:0"
			case "nor":
				row["capacity_source"] = K3RAM
			case "unchecked":
				delete(row, "layout_source_digest")
			case "bad-size":
				row["size"] = -512
			case "empty":
				row["partitions"] = []any{}
			case "overlap":
				second["offset"] = first["offset"]
			case "misaligned":
				first["size"] = 512
			case "outside":
				second["size"] = row["size"]
			case "empty-name":
				second["name"] = ""
			case "duplicate-name":
				second["name"] = first["name"]
			}
			out, err := K1Inventory(doc)
			if scenario != "checked" {
				if err == nil || out != nil {
					t.Fatal("invalid layout accepted", out)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(out)
			if !ValidK1Inventory(raw) || strings.Contains(string(raw), "ignored") ||
				out["storages"].([]Document)[0]["partitions"].([]Document)[0]["name"] != "ESP" {
				t.Fatal(string(raw))
			}
			for key, value := range (Document{"default_storage": "mmc:0", "boot_priority_editable": true, "versions_supported": true, "full_backup": true}) {
				old := out[key]
				out[key] = value
				raw, _ = json.Marshal(out)
				if ValidK1Inventory(raw) {
					t.Error("journal accepted altered field", key)
				}
				out[key] = old
			}
			doc["ok"] = true
			if _, err = Inventory(doc, nil, nil); err == nil {
				t.Fatal("K3 inventory admitted an active alias")
			}
		})
	}
}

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
