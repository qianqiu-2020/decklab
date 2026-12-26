package flashplan

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"
)

func TestCardPackageBootChain(t *testing.T) {
	for _, family := range []string{"k1", "k3"} {
		for _, mode := range []string{cardBoot, cardProduction} {
			for _, fault := range []string{"bad-chip", "wrong-sector", "misplaced", "wrong-address", "empty-fsbl", "bad-magic", "bad-source-table"} {
				if fault == "bad-source-table" && mode != cardProduction {
					continue
				}
				t.Run(family+"-"+mode+"-"+fault, func(t *testing.T) {
					files := cardSample(family)
					table := cardSystemTable
					if mode == cardProduction && fault != "bad-source-table" {
						table = cardFactoryTable
					}
					name := "bundle/" + table
					var doc map[string]any
					if err := json.Unmarshal(files[name], &doc); err != nil {
						t.Fatal(err)
					}
					for _, v := range doc["partitions"].([]any) {
						part := v.(map[string]any)
						switch part["name"] {
						case "bootinfo":
							record := files["bundle/"+part["image"].(string)]
							switch fault {
							case "bad-chip":
								record[8] ^= 1
							case "wrong-sector":
								record[17] ^= 1
							case "wrong-address":
								record[33] ^= 1
							}
						case "fsbl":
							n := "bundle/" + part["image"].(string)
							switch fault {
							case "misplaced", "bad-source-table":
								part["offset"] = "1537K"
								part["size"] = "16K"
								if family == "k1" {
									part["offset"] = "129K"
								}
							case "empty-fsbl":
								files[n] = []byte{0, 1}
							case "bad-magic":
								files[n][0] ^= 1
							}
						}
					}
					files[name], _ = json.Marshal(doc)
					req, d := cardFixture(t, family, makeTar(t, files, true), "sd", 128<<20)
					req.Mode = mode
					if _, err := RunRemovable("media-plan", req, d, nil); err == nil || d.downloads != 0 {
						t.Fatal("bad boot chain accepted")
					}
				})
			}
		}
	}
}

func TestCardBuildrootOffsets(t *testing.T) {
	for _, test := range []string{"contiguous", "first", "null", "unaligned", "after-remainder", "bad-value", "overlap", "other-family", "production", "hidden-root", "unknown-file"} {
		t.Run(test, func(t *testing.T) {
			chip := "k1"
			if test == "other-family" {
				chip = "k3"
			}
			table := cardSystemTable
			if test == "production" {
				table = cardFactoryTable
			}
			files := cardSample(chip)
			data := files["bundle/"+table]
			var recipe map[string]any
			if e := json.Unmarshal(data, &recipe); e != nil {
				t.Fatal(e)
			}
			parts := recipe["partitions"].([]any)
			p := func(i int) map[string]any { return parts[i].(map[string]any) }
			delete(p(2), "offset")
			delete(p(3), "offset")
			switch test {
			case "first":
				delete(p(0), "offset")
			case "null":
				p(2)["offset"] = nil
			case "unaligned":
				p(1)["size"] = "130"
			case "after-remainder":
				p(1)["size"] = "-"
			case "bad-value":
				p(2)["offset"] = ""
			case "overlap":
				p(1)["size"] = "5M"
			case "hidden-root":
				p(len(parts) - 1)["hidden"] = true
			case "unknown-file":
				p(1)["image"] = "unknown.bin"
			}
			name := "bundle/" + table
			files[name], _ = json.Marshal(recipe)
			req, d := cardFixture(t, chip, makeTar(t, files, true), "sd", 128<<20)
			if test == "production" {
				req.Mode = cardProduction
			}
			r, err := RunRemovable("media-plan", req, d, nil)
			if test == "contiguous" {
				if err != nil {
					t.Fatal(err)
				}
				plan := r["plan"].(*cardPlan)
				if plan.Writes[1].Offset != 384<<10 || plan.Writes[2].Offset != (1<<20)+(384<<10) {
					t.Fatal("implicit offset did not use previous extent")
				}
			} else if err == nil {
				t.Fatal("invalid recipe yielded a write plan")
			}
			if d.downloads != 0 {
				t.Fatal("preview wrote to media")
			}
		})
	}
	preceding := []PackagePartition{{Size: 512, Offset: 2048}}
	if _, e := contiguousK1Start(cardSystemTable, "mtd", []string{"k1x"}, preceding); e == nil {
		t.Fatal("MTD accepted")
	}
	for _, chips := range [][]string{nil, {"k3"}, {"k1x", "k3"}} {
		if _, e := contiguousK1Start(cardSystemTable, "gpt", chips, preceding); e == nil {
			t.Fatal("unsupported chips", chips)
		}
	}
}

func TestCardFactoryFragments(t *testing.T) {
	files := map[string]cardFragment{
		"factory/bootinfo_sd.bin":  cardBytes(make([]byte, 80)),
		"partition_universal.json": cardBytes([]byte("table")),
		"partition_universe.json":  cardBytes([]byte("other table")),
		"rootfs.ext4":              {file: "large", size: (8 << 30) + 123, offset: 1024},
	}
	root, sub, e := fatFiles(files)
	if e != nil || len(root) != 8 || len(sub) != 1 {
		t.Fatal(len(root), len(sub), e)
	}
	for i, entry := range root[2:7] {
		size := int64(2 << 30)
		if i == 4 {
			size = 123
		}
		if entry.name != fmt.Sprintf("rootfs_%d.ext4", i+1) || entry.source.size != size || entry.source.offset != 1024+int64(i)*(2<<30) {
			t.Fatalf("wrong fragment %d", i+1)
		}
	}
	if _, e = fatDirectory(root, 0); e != nil {
		t.Fatal(e)
	}
	if _, e = cardFAT(8<<20, 512<<20, "test", files); e == nil {
		t.Fatal("rootfs exceeds FAT capacity")
	}
	if _, e = cardFAT(8<<20, 16<<30, "test", files); e != nil {
		t.Fatal(e)
	}
	for bad, entry := range map[string]cardFragment{
		"rootfs_2.ext4": {size: 1}, "factory/Bootinfo_sd.bin": {size: 1}, "../test": {size: 1}, "factory/other/file": {size: 1}, "empty": {}, "different.img": {size: 4 << 30},
	} {
		value := maps.Clone(files)
		value[bad] = entry
		if _, _, e = fatFiles(value); e == nil {
			t.Fatal("accepted", bad)
		}
	}
}
