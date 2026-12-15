package stationflash

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPackageECRecipe(t *testing.T) {
	const stage = "  - stage: {file: 'ec.bin', skip_fail: true}\n"
	const flash = "  - oem: {args: 'ec:flash', skip_fail: true}\n"
	for _, tc := range []struct {
		name, chip, actions, want string
		ok                        bool
	}{
		{"declared", "k3", stage + flash, "ec.bin", true},
		{"named variant", "k3", strings.Replace(stage, "ec.bin", "ec-k3-pico-itx.bin", 1) + flash, "ec-k3-pico-itx.bin", true},
		{"not requested", "k3", "  - getvar: {args: version}\n", "", true},
		{"wrong family", "k1x", stage + flash, "", false},
		{"not paired", "k3", stage, "", false},
		{"orphan", "k3", flash, "", false},
		{"order", "k3", flash + stage, "", false},
		{"duplicate", "k3", stage + flash + flash, "", false},
		{"replaced payload", "k3", stage + "  - stage: {file: other.bin}\n" + flash, "", false},
		{"conditional", "k3", strings.Replace(stage, "skip_fail", "skip_when", 1) + flash, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r packageRecipe
			if e := yaml.Unmarshal([]byte("version: 1.0\nsupport: ['"+tc.chip+"']\nactions:\n"+tc.actions), &r); e != nil {
				t.Fatal(e)
			}
			got, ok := r.ecMember()
			if ok != tc.ok || ok && got != tc.want {
				t.Fatalf("member %q valid %v", got, ok)
			}
		})
	}
}

func TestPackageECVersionBinding(t *testing.T) {
	b := make([]byte, 128)
	copy(b, []byte("\xe1\x00image\x01"))
	manifest := fmt.Sprintf("PROJECT_NAME=k3-pico-itx\nFW_FILE=ec.bin\nFW_VERSION=SPACEMIT_PICO_ITX-V00.2A\nFW_SIZE_BYTES=128\nFW_SHA256=%s\n", checksum(b))
	ec := bundledEC("ec.bin", b, []byte(manifest), b)
	if ec["version_text"] != "V00.2A" || ec["version"] != int64(42) || ec["sha256"] != checksum(b) || ec["size"] != len(b) || ec["member"] != "ec.bin" {
		t.Fatal(ec)
	}
	for _, other := range []string{
		strings.Replace(manifest, "k3-pico-itx", "unknown", 1),
		strings.Replace(manifest, "FW_FILE=ec.bin", "FW_FILE=other", 1),
		strings.Replace(manifest, checksum(b), strings.Repeat("a", 64), 1),
		strings.Replace(manifest, "128", "127", 1),
		strings.Replace(manifest, "V00.2A", "V00.00", 1),
		strings.Replace(manifest, "V00.2A", "$(echo V00.2A)", 1),
		manifest + "FW_FILE=ec.bin\n",
	} {
		if bundledEC("ec.bin", b, []byte(other), b) != nil {
			t.Error("accepted inconsistent firmware manifest")
		}
	}
	other := bytes.Clone(b)
	other[75]++
	if bundledEC("ec.bin", b, []byte(manifest), other) != nil {
		t.Error("rootfs contains a different firmware")
	}
	b[0] = 0
	if bundledEC("ec.bin", b, []byte(strings.Replace(manifest, str(ec, "sha256"), checksum(b), 1)), b) != nil {
		t.Error("invalid image header")
	}
}

func TestPackageECScope(t *testing.T) {
	mtd := Document{"format": "mtd", "name": "partition_4M.json", "selected": true, "referenced": true, "partitions": []any{Document{"payload": "factory/bootinfo_spinor.bin"}}}
	gpt := Document{"format": "gpt", "name": "partition_universal.json", "selected": true, "referenced": true}
	prep := Document{"catalogue": []any{mtd, gpt}, "ec": Document{"member": "ec.bin"}, "ec_checked": true}
	if !CombinedPackage(prep) {
		t.Fatal("expected a paired package")
	}
	for _, tc := range []struct {
		mode, scope string
		skip, want  bool
	}{
		{"full", "partition_4M.json", false, true},
		{"full", "partition_4M.json", true, false},
		{"full", "system", false, false},
		{"full", "", false, false},
		{"partitions", "", false, false},
	} {
		q := Document{"mode": tc.mode, "profile": Document{"id": "auto-spacemit-gpt-v1"}}
		SetCatalogue(q, prep, Document{"skip_ec": tc.skip}, tc.scope)
		if (q["ec"] != nil) != tc.want {
			t.Errorf("changed EC scope for %+v", tc)
		}
	}
	p := preparedPackage{}
	r := packageRecipe{Support: []string{"k3"}, Actions: []map[string]Document{{"stage": {"file": "ec.bin"}}, {"oem": {"args": "ec:flash"}}}}
	if !p.checkPackageEC(prep, r) {
		t.Fatal("existing matched EC release lost")
	}
	delete(prep, "ec")
	if p.checkPackageEC(prep, r) {
		t.Fatal("declared EC without evidence accepted")
	}
	mtd["referenced"] = false
	if CombinedPackage(prep) {
		t.Fatal("unreferenced firmware selected")
	}
	mtd["name"], mtd["referenced"] = "partition_flash.json", true
	if CombinedPackage(prep) {
		t.Fatal("auxiliary table selected")
	}
}
