package stationflash

import (
	"bytes"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationimage"
)

// Use the same one-operation-per-action representation as the image
// importer. This reader selects metadata only. The executor validates the
// complete recipe and checks the live board again before any EC write.
type packageRecipe struct {
	Support []string              `yaml:"support"`
	Actions []map[string]Document `yaml:"actions"`
}

func (r packageRecipe) families() []any {
	found := []any{}
	if slices.Contains(r.Support, "k1x") || slices.Contains(r.Support, "k1pro") {
		found = append(found, "k1")
	}
	if slices.Contains(r.Support, "k3") {
		found = append(found, "k3")
	}
	return found
}

func (r packageRecipe) ecMember() (string, bool) {
	var member string
	paired := false
	for _, action := range r.Actions {
		if len(action) != 1 {
			return "", false
		}
		if member != "" && !paired && action["oem"]["args"] != "ec:flash" {
			return "", false
		}
		stage := action["stage"]
		switch name := str(stage, "file"); name {
		case "ec.bin", "ec-k3-pico-itx.bin":
			if member != "" || !empty(stage["skip_when"]) {
				return "", false
			}
			member = name
		}
		if oem := action["oem"]; oem["args"] == "ec:flash" {
			if member == "" || paired || !empty(oem["skip_when"]) {
				return "", false
			}
			paired = true
		}
	}
	return member, member == "" || paired && slices.Contains(r.Support, "k3")
}

const ecDirectory = "usr/lib/firmware/k3-pico-itx/"

var picoVersion = regexp.MustCompile(`^SPACEMIT_PICO_ITX-(V([0-9A-Fa-f]{2})\.([0-9A-Fa-f]{2}))$`)

// A system image may predate the separate EC release descriptor. Its
// firmware package supplies a version bound to an exact size and SHA-256.
// Read literal fields only. Never evaluate shell input or infer a version
// from the file name, a build date or the controller already on the board.
func bundledEC(member string, payload, manifest, installed []byte) Document {
	if len(payload) < 64 || len(payload) > 0x3b400 || len(payload)%4 != 0 ||
		!bytes.HasPrefix(payload, []byte("\xe1\x00image\x01")) || !bytes.Equal(payload, installed) {
		return nil
	}
	fields := map[string]string{}
	for line := range strings.Lines(string(manifest)) {
		key, value, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		if _, duplicate := fields[key]; duplicate || !ok || key == "" {
			return nil
		}
		fields[key] = value
	}
	sum := checksum(payload)
	if fields["PROJECT_NAME"] != "k3-pico-itx" || fields["FW_FILE"] != "ec.bin" ||
		fields["FW_SIZE_BYTES"] != strconv.Itoa(len(payload)) || fields["FW_SHA256"] != sum {
		return nil
	}
	m := picoVersion.FindStringSubmatch(fields["FW_VERSION"])
	if m == nil {
		return nil
	}
	version, e := strconv.ParseUint(m[2]+m[3], 16, 16)
	if e != nil || version == 0 {
		return nil
	}
	return Document{"member": member, "sha256": sum, "size": len(payload), "version": int64(version), "version_text": m[1]}
}

// The controller member name affects which boards the loader accepts. Do
// not rename a legacy ec.bin to a board-specific release or use an
// unreferenced file as permission to update the controller.
func (p preparedPackage) checkPackageEC(result Document, recipe packageRecipe) bool {
	member, ok := recipe.ecMember()
	if !ok {
		return false
	}
	if ec := sub(result, "ec"); ec != nil {
		return ec["member"] == member
	}
	if member == "" {
		return true
	}
	if p.files["firmware-bundle.json"] != nil || p.files["ec-release.json"] != nil {
		return false
	}
	var root Document
	tables, _ := result["catalogue"].([]any)
	for _, t := range tables {
		table, _ := t.(Document)
		if table["name"] != "partition_universal.json" || table["format"] != "gpt" || table["selected"] != true || table["referenced"] != true {
			continue
		}
		parts, _ := table["partitions"].([]any)
		for _, v := range parts {
			part, _ := v.(Document)
			if part["name"] != "rootfs" {
				continue
			}
			if root != nil || part["available"] != true {
				return false
			}
			root = p.payload(str(part, "payload"))
			if root == nil || root["sha256"] != part["sha256"] {
				return false
			}
		}
	}
	if root == nil {
		return false
	}
	payload, e := p.member(member)
	if e != nil {
		return false
	}
	f, e := payloadFile([]string{p.dir}, filepath.Join(p.root, str(root, "name")))
	if e != nil {
		return false
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || st.Size() != count64(root["size"]) {
		return false
	}
	const info, binary = ecDirectory + "manifest.env", ecDirectory + "ec.bin"
	files, e := stationimage.ExtFiles(f, st.Size(), map[string]int64{info: 4096, binary: 0x3b400})
	if e != nil {
		return false
	}
	ec := bundledEC(member, payload, files[info], files[binary])
	if ec == nil {
		return false
	}
	result["ec"] = ec
	return true
}
