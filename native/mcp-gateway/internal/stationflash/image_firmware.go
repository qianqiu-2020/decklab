package stationflash

import (
	"math"
	"regexp"
	"slices"
	"strings"
)

type componentReceipt struct {
	version  int64
	cabinets []string
}

var releaseText = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$")

func (p preparedPackage) firmware(result Document) error {
	bundle, e := p.record("firmware-bundle.json")
	if e != nil {
		return e
	}
	scope := str(bundle, "scope")
	if scope != "k1_nor_firmware_flash_bundle" && scope != "k3_nor_firmware_flash_bundle" {
		return nil
	}
	rows := []any{}
	add := func(name, member string, receipt Document, release any, key string) {
		f := p.files[member]
		if f == nil {
			return
		}
		version := count64(release)
		if receipt[key] != f["sha256"] || count64(receipt["bytes"]) != count64(f["size"]) || version < 1 || version > math.MaxUint32 {
			version = 0
		}
		row := Document{"name": name, "member": member, "sha256": f["sha256"], "version": nil}
		if c, ok := cabComponents[[3]string{scope[:2], name, str(f, "sha256")}]; ok && (version == 0 || version == c.version) {
			version = c.version
			row["cab_digests"] = slices.Clone(c.cabinets)
		}
		if version != 0 {
			row["version"] = version
		}
		rows = append(rows, row)
	}
	rec, e := p.record("build-receipts/uboot_receipt.json")
	if e != nil {
		return e
	}
	c := sub(rec, "components")
	boot := sub(c, "bootinfo")
	add("BootInfo", "factory/bootinfo_spinor.bin", boot, boot["release_version"], "sha256")
	add("FSBL", "factory/FSBL.bin", sub(c, "fsbl"), rec["spl_release_version"], "sha256")
	for _, r := range [][4]string{{"OpenSBI", "fw_dynamic.itb", "release_version", "sha256"}, {"ESOS", "esos.itb", "release_version", "sha256"}, {"EDK2", "edk2.itb", "edk2_numeric_version", "fit_sha256"}} {
		entry, e := p.record("build-receipts/" + strings.ToLower(r[0]) + "_receipt.json")
		if e != nil {
			return e
		}
		add(r[0], r[1], entry, entry[r[2]], r[3])
	}
	if bundle["ec_included"] == true || p.files["ec-release.json"] != nil {
		r, e := p.record("ec-release.json")
		if e != nil {
			return e
		}
		member, other := "ec.bin", "ec-k3-pico-itx.bin"
		if _, has := r["upstream_archive"]; has {
			member, other = other, member
		}
		image, ec := sub(r, "image"), p.files[member]
		version, n := count64(r["version"]), count64(ec["size"])
		if scope != "k3_nor_firmware_flash_bundle" || bundle["ec_included"] != true || r["scope"] != "csce2010_ec_firmware_release" || count64(r["schema_version"]) != 1 || r["board"] != "spacemit,k3-pico-itx" || r["controller"] != "csce2010" || r["guid"] != "d1b9c82f-97c4-4b1c-8085-c193fea3c813" || version <= 0 || version > math.MaxUint32 || !releaseText.MatchString(str(r, "version_text")) || p.files[other] != nil || image["file"] != "ec.bin" || ec == nil || image["sha256"] != ec["sha256"] || count64(image["bytes"]) != n || n < 64 || n > 0x3b400 || n%4 != 0 {
			return &Failure{Status: 409, Message: "EC 发布记录与固件或适用板型不一致，请核对镜像包"}
		}
		result["ec"] = Document{"member": member, "size": n, "version": version, "version_text": r["version_text"], "sha256": ec["sha256"]}
		add("EC", member, image, version, "sha256")
	}
	if len(rows) > 0 {
		result["firmware_versions"] = rows
	}
	return nil
}
