package flashplan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Use a small complete archive in the ordinary importer. The optional
// TestCardArchive exercises the same code with actual distribution packages.
func cardSample(family string) map[string][]byte {
	files := packageFiles()
	if family == "k1" {
		files["bundle/fastboot.yaml"] = bytes.ReplaceAll(files["bundle/fastboot.yaml"], []byte("[k3]"), []byte("[k1x]"))
	}
	for _, production := range []bool{false, true} {
		type item = map[string]any
		var rows []item
		var manifest = []string{cardTablesPattern, "bootfs.img", "rootfs.ext4"}
		add := func(name, at, size, file string, hidden bool) {
			rows = append(rows, item{"name": name, "offset": at, "size": size, "image": file, "hidden": hidden})
			manifest = append(manifest, file)
			files["bundle/"+file] = []byte("fixture:" + file)
		}
		if family == "k3" {
			add("bootinfo", "1M", "128K", "factory/bootinfo_block.bin", true)
			add("fsbl", "1536K", "512K", "fsbl.bin", false)
			add("esos", "2M", "1M", "esos.bin", true)
		} else {
			n := "512"
			if production {
				n = "80B"
			}
			add("bootinfo", "0K", n, "factory/bootinfo_sd.bin", true)
			add("fsbl", "128K", "256K", "fsbl.bin", false)
		}
		kind, file, start := "BLCK", "block", int64(1536<<10)
		if family == "k1" {
			kind, file, start = "SDC\x00", "sd", 128<<10
		}
		record := make([]byte, 80)
		copy(record, "\xf0\x14\x07\xb0\x01\x00\x01\x00"+kind)
		cardPut32(record, 16, cardSector)
		cardPut32(record, 32, start)
		files["bundle/factory/bootinfo_"+file+".bin"] = record
		copy(files["bundle/fsbl.bin"], "\xe0\xd1\xde\x06")
		for i, n := range []string{"opensbi", "uboot", "env"} {
			add(n, fmt.Sprintf("%dM", 3+i), "1M", n+".bin", false)
		}
		name := cardSystemTable
		if production {
			rows = append(rows, item{"name": "bootfs", "offset": "7M", "size": "-", "image": manifest, "type": "FAT32"})
			name = cardFactoryTable
		} else {
			add("bootfs", "7M", "1M", "bootfs.img", false)
			add("rootfs", "8M", "-", "rootfs.ext4", false)
		}
		files["bundle/"+name], _ = json.Marshal(item{"version": "1.0", "format": "gpt", "partitions": rows})
	}
	files["bundle/bootfs.img"] = testBootVolume("")
	return files
}

func TestCardUSBProductHint(t *testing.T) {
	line := "DL_MEDIA usb1 262144 " + strings.Repeat("a", 64)
	for _, hint := range []string{"1209:7abc", "1209:7abc/9Ab1"} {
		media, err := parseCardScan(line+" "+hint+"\nDL_END 1 1\n", "k3")
		if err != nil || len(media) != 1 || media[0].USBHint != hint {
			t.Fatalf("missing product hint: %v", err)
		}
	}
	for _, hint := range []string{"1209:7abc/123456", "1209:7abc/abc?", "1209:7abc/abc1 extra", "blank", "17:06"} {
		if _, err := parseCardScan(line+" "+hint+"\nDL_END 1 1\n", "k3"); err == nil {
			t.Fatal("invalid USB identification hint accepted")
		}
	}
	if _, err := parseCardScan(strings.Replace(line, "usb1", "sd", 1)+" 1209:7abc\nDL_END 1 1\n", "k3"); err == nil {
		t.Fatal("USB hint accepted on SD")
	}
}

func TestCardScanRequiresDistinctMedia(t *testing.T) {
	a := "DL_MEDIA usb0 262144 " + strings.Repeat("a", 64) + "\n"
	b := "DL_MEDIA usb1 262144 " + strings.Repeat("b", 64) + "\n"
	end := "DL_END 1 2\n"
	if disks, err := parseCardScan(a+b+end, "k3"); err != nil || len(disks) != 2 {
		t.Fatalf("distinct sticks rejected: %v", err)
	}
	for _, report := range []string{
		a + a + end,
		a + strings.Replace(a, "usb0", "usb1", 1) + end,
		a + strings.Replace(b, "usb1", "usb0", 1) + end,
		a + b, a + end, a + b + end + end, end + a + b,
		a + strings.Replace(b, "usb1", "usb7", 1) + end,
		a + strings.Replace(b, "usb1", "mmc2", 1) + end,
	} {
		if disks, err := parseCardScan(report, "k3"); err == nil || len(disks) > 0 || ErrorCode(err) != "card-media-ambiguous" {
			t.Fatalf("ambiguous scan accepted: %q", report)
		}
	}
	if _, err := parseCardScan(a+b+end, "k1"); err == nil {
		t.Fatal("K1 offered USB storage")
	}
	for code, msg := range map[string]string{
		"card-loader-unavailable": "card loader unavailable: unsupported command",
		"card-bootfs-installer":   "card image rejected: bootfs contains an installer marker",
		"card-bootfs-unreadable":  "bootfs directory unavailable: invalid metadata",
		"card-layout-unsupported": "card image rejected: missing partition table",
		"card-media-changed":      "selected removable medium missing or changed",
		"card-plan-changed":       "sealed card plan changed",
		"verify-failed":           "card readback mismatch",
		"card-capacity":           "card image rejected: payload exceeds bootfs capacity",
	} {
		if got := ErrorCode(errors.New(msg)); got != code {
			t.Errorf("unexpected diagnosis %s, want %s", got, code)
		}
	}
}

func TestCardTransport(t *testing.T) {
	for _, pair := range [][2]string{{"k1", "sd"}, {"k3", "sd"}, {"k3", "usb0"}, {"k3", "usb6"}} {
		chip, slot := pair[0], pair[1]
		for _, mode := range []string{cardBoot, cardProduction} {
			t.Run(chip+"-"+slot+"-"+mode, func(t *testing.T) {
				req, d := cardFixture(t, chip, makeTar(t, cardSample(chip), true), slot, 128<<20)
				req.Mode = mode
				inv, err := RunRemovable("media-inventory", req, d, nil)
				if err != nil || len(inv["media"].([]cardDisk)) != 1 || d.downloads != 0 {
					t.Fatal(inv, err)
				}
				r, err := RunRemovable("media-plan", req, d, nil)
				if err != nil || d.downloads != 0 {
					t.Fatal(err)
				}
				original := r["plan"].(*cardPlan)
				body, err := json.Marshal(original)
				if err != nil || json.Unmarshal(body, &req.CardPlan) != nil {
					t.Fatal("could not round-trip card plan")
				}
				if out := os.Getenv("DECKLAB_CARD_PLAN_OUTPUT"); out != "" {
					fd, e := os.OpenFile(filepath.Join(out, chip+"-"+slot+"-"+mode+".json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
					if e != nil {
						t.Fatal(e)
					}
					if _, e = fd.Write(body); e != nil {
						t.Fatal(e)
					}
					if e = fd.Close(); e != nil {
						t.Fatal(e)
					}
				}
				req.TaskID, req.AttemptID = "one", "one"
				res, err := RunRemovable("media-execute", req, d, nil)
				if err != nil || d.downloads == 0 || d.hashes != d.writes || d.downloads != d.writes || res["verified_bytes"] != original.Total || res["boot_result"] != "not-requested" {
					t.Fatal(res, err)
				}
				checkCardGPT(t, d)
				if chip == "k1" {
					var data [80]byte
					if _, err := d.medium.ReadAt(data[:], 0); err != nil || !bytes.Equal(data[:], cardSample("k1")["bundle/factory/bootinfo_sd.bin"]) {
						t.Fatal("missing SD bootinfo", err)
					}
				}
				if mode == cardProduction {
					var data [512]byte
					if _, err := d.medium.ReadAt(data[:], 7<<20); err != nil || string(data[82:90]) != "FAT32   " {
						t.Fatal("missing bootfs FAT32", err)
					}
				}
			})
		}
	}
}

func TestCardRejectBeforeWriting(t *testing.T) {
	for _, why := range []string{"replug", "wrong-serial", "changed-card", "missing", "changed-capacity", "internal", "wrong-receipt", "plan-edited", "reset", "different-profile", "optional-verify", "cancel", "wrong-family", "wrong-task", "wrong-size", "wrong-id", "different-port"} {
		t.Run(why, func(t *testing.T) {
			req, dev := cardFixture(t, "k3", makeTar(t, cardSample("k3"), true), "usb0", 128<<20)
			plan, e := RunRemovable("media-plan", req, dev, nil)
			if e != nil {
				t.Fatal(e)
			}
			req.CardPlan = plan["plan"].(*cardPlan)
			req.TaskID, req.AttemptID = "task", "task"
			var emit Emit
			switch why {
			case "replug":
				req.TargetGeneration = "next"
			case "wrong-serial":
				req.BoardSerial = "other"
			case "changed-card":
				req.MediaID = strings.Repeat("1", 64)
			case "missing":
				dev.missing = true
			case "changed-capacity":
				dev.blocks += 512
			case "internal":
				req.TargetStorage = "mmc:2"
			case "wrong-receipt":
				req.CardPlan.Board = "other"
			case "plan-edited":
				req.CardPlan.Writes[0].Offset += 512
			case "reset":
				req.ResetAfter = true
			case "different-profile":
				req.Profile.ID = "other"
			case "optional-verify":
				req.Verify = "off"
			case "cancel":
				emit = func(e Event) error {
					if e.Phase == "checking-image" {
						return errors.New("cancelled")
					}
					return nil
				}
			case "wrong-family":
				req.Profile.ChipFamily = "k1"
			case "wrong-task":
				req.AttemptID = "another"
			case "wrong-size":
				dev.blocks = 4096
			case "wrong-id":
				req.TargetID = "other"
			case "different-port":
				req.Device.PortPath = []int{4, 2}
			}
			if _, err := RunRemovable("media-execute", req, dev, emit); err == nil || dev.downloads != 0 {
				t.Fatal("unexpected transfer", dev.downloads, err)
			}
		})
	}
}

func TestCardWriteFailure(t *testing.T) {
	for _, why := range []string{"cancel", "lost-ack", "bad-hash", "removed-after-verify"} {
		t.Run(why, func(t *testing.T) {
			req, dev := cardFixture(t, "k1", makeTar(t, cardSample("k1"), true), "sd", 128<<20)
			r, err := RunRemovable("media-plan", req, dev, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.CardPlan = r["plan"].(*cardPlan)
			req.TaskID, req.AttemptID = "one", "one"
			dev.failWrite, dev.failHash = why == "lost-ack", why == "bad-hash"
			emit := func(e Event) error {
				if why == "cancel" && e.Phase == "writing" {
					return errors.New("cancelled")
				}
				if why == "removed-after-verify" && e.Phase == "verifying" {
					dev.missing = true
				}
				return nil
			}
			_, err = RunRemovable("media-execute", req, dev, emit)
			var outcome *OutcomeError
			if !errors.As(err, &outcome) || outcome.Result["verify_result"] == "verified" || outcome.Result["boot_result"] != "not-requested" {
				t.Fatal(err)
			}
			if why == "cancel" || why == "lost-ack" {
				if dev.writes != 1 || dev.downloads != 1 || dev.hashes != 0 || outcome.Result["write_result"] != "unknown-or-partial" {
					t.Fatal("unexpected retry", outcome)
				}
			} else if dev.hashes == 0 || outcome.Result["write_result"] != "completed" {
				t.Fatal(outcome)
			}
		})
	}
}

func TestCardVerificationChoice(t *testing.T) {
	for _, policy := range []string{"", "none", "required", "if-supported"} {
		for _, mode := range []string{cardBoot, cardProduction} {
			t.Run(mode+"/"+policy, func(t *testing.T) {
				chip, slot := "k1", "sd"
				if mode == cardProduction {
					chip, slot = "k3", "usb0"
				}
				req, dev := cardFixture(t, chip, makeTar(t, cardSample(chip), true), slot, 128<<20)
				req.Mode, req.Verify = mode, policy
				report, err := RunRemovable("media-plan", req, dev, nil)
				if err != nil {
					t.Fatal(err)
				}
				plan := report["plan"].(*cardPlan)
				want := policy
				if want == "" {
					want = "none"
				}
				if plan.Verify != want {
					t.Fatalf("preview used %q", plan.Verify)
				}
				req.TaskID, req.AttemptID, req.CardPlan = "one", "one", plan
				changed := req
				changed.Verify = "none"
				if want == "none" {
					changed.Verify = "required"
				}
				if _, err = RunRemovable("media-execute", changed, dev, nil); err == nil || dev.downloads != 0 {
					t.Fatal("write accepted after policy change")
				}
				phase := false
				dev.failHash = want == "none"
				result, err := RunRemovable("media-execute", req, dev, func(e Event) error {
					phase = phase || e.Phase == "verifying"
					return nil
				})
				if err != nil || result["ok"] != true || result["written_bytes"] != plan.Total || dev.writes == 0 {
					t.Fatal(result, err)
				}
				if want == "none" {
					if dev.hashes != 0 || phase || result["verified_bytes"] != int64(0) || result["verify_result"] != "not-requested" {
						t.Fatal("unexpected readback", result)
					}
				} else if !phase || dev.hashes != dev.writes || result["verified_bytes"] != plan.Total || result["verify_result"] != "verified" {
					t.Fatal(result)
				}
			})
		}
	}
}

func TestCardDefaultChecksFinalIdentity(t *testing.T) {
	req, dev := cardFixture(t, "k1", makeTar(t, cardSample("k1"), true), "sd", 128<<20)
	req.Verify = ""
	r, err := RunRemovable("media-plan", req, dev, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.CardPlan, req.TaskID, req.AttemptID = r["plan"].(*cardPlan), "one", "one"
	_, err = RunRemovable("media-execute", req, dev, func(e Event) error {
		if e.Phase == "writing" && e.Done == req.CardPlan.Total {
			dev.missing = true
		}
		return nil
	})
	var failed *OutcomeError
	if !errors.As(err, &failed) || dev.hashes != 0 || failed.Result["write_result"] != "completed" || failed.Result["verify_result"] != "not-requested" || failed.Result["ok"] == true {
		t.Fatal(err)
	}
}
