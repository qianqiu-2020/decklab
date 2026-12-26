package flashplan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"goflash/internal/config"
)

// Do not feed a production recipe to the normal package flasher. Its image
// list describes files on the card, NOT destinations on the attached board.
const (
	cardBoot          = "boot-card"
	cardProduction    = "production-card"
	cardSystemTable   = "partition_universal.json"
	cardFactoryTable  = "partition_flash.json"
	cardTablesPattern = "/partition_.+.json$/"
)

var (
	cardFileName = regexp.MustCompile(`^(factory/)?[A-Za-z0-9_-]{1,64}(\.[A-Za-z0-9_-]{1,16})?$`)
	cardPartName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,36}$`)
)

type cardRecipe struct {
	Version    string `json:"version"`
	Format     string `json:"format"`
	Partitions []struct {
		Name     string          `json:"name"`
		Hidden   bool            `json:"hidden"`
		Offset   json.RawMessage `json:"offset"`
		Size     json.RawMessage `json:"size"`
		Image    json.RawMessage `json:"image"`
		Type     string          `json:"type"`
		Comment  string          `json:"comment"`
		Holes    string          `json:"holes"`
		Compress string          `json:"compress"`
	} `json:"partitions"`
}

type cardPackage struct {
	prepared *ImagePreparation
	files    map[string]Write
}

func (pkg *cardPackage) file(name string) (Write, error) {
	if !cardFileName.MatchString(name) {
		return Write{}, fmt.Errorf("unsupported card file %q", name)
	}
	if p, ok := pkg.files[name]; ok {
		return p, nil
	}
	source := name
	if expanded := pkg.prepared.Expanded[name]; expanded != "" {
		source = expanded
	}
	p, err := Payload(pkg.prepared.Root, source, pkg.prepared)
	if err != nil {
		return Write{}, fmt.Errorf("missing or changed card file %s", name)
	}
	pkg.files[name] = p
	return p, nil
}

func (pkg *cardPackage) small(name string, limit int64) ([]byte, error) {
	p, err := pkg.file(name)
	if err != nil {
		return nil, err
	}
	if p.Size > limit {
		return nil, fmt.Errorf("card file too large: %s", name)
	}
	data, err := os.ReadFile(p.Path)
	sum := sha256.Sum256(data)
	if err != nil || int64(len(data)) != p.Size || hex.EncodeToString(sum[:]) != p.SHA256 {
		return nil, fmt.Errorf("changed card file %s", name)
	}
	return data, nil
}

func (pkg *cardPackage) recipe(table string) (*cardRecipe, error) {
	data, err := pkg.small(table, 1<<20)
	if err != nil {
		return nil, err
	}
	var r cardRecipe
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if uniqueJSON(data) != nil || d.Decode(&r) != nil || r.Version != "1.0" ||
		len(r.Partitions) == 0 || len(r.Partitions) > cardEntries {
		return nil, fmt.Errorf("invalid card table %s", table)
	}
	return &r, nil
}

func cardSize(raw json.RawMessage, remaining bool) (int64, error) {
	// Some K1 production packages use "80B" in place of "80".
	var text string
	if json.Unmarshal(raw, &text) == nil && strings.HasSuffix(text, "B") {
		raw, _ = json.Marshal(strings.TrimSuffix(text, "B"))
	}
	return parsePackageSize(raw, remaining)
}

// K1 Buildroot leaves consecutive firmware starts implicit. Match the K1
// partition reader: a missing offset continues at the preceding extent.
// Never apply this to MTD, a first partition, a previous remainder or a
// malformed explicit offset. Use the same rule during offline preparation.
func contiguousK1Start(table, format string, support []string, previous []PackagePartition) (int64, error) {
	if table == cardSystemTable && format == "gpt" && len(support) > 0 && len(previous) > 0 {
		for _, family := range support {
			if family != "k1x" && family != "k1pro" {
				return 0, fmt.Errorf("unknown implicit partition offset")
			}
		}
		p := previous[len(previous)-1]
		return cardNextOffset(p.Offset, p.Size)
	}
	return 0, fmt.Errorf("missing partition offset")
}

func cardNextOffset(start, size int64) (int64, error) {
	if start <= 0 || start%cardSector != 0 || size <= 0 || size%cardSector != 0 || size > 1<<63-1-start {
		return 0, fmt.Errorf("invalid preceding extent for implicit partition offset")
	}
	return start + size, nil
}

func parseCardParts(r *cardRecipe, family string, size int64, production bool) ([]cardPart, error) {
	if r.Format != "gpt" || (family != "k1" && family != "k3") || size < 64<<20 || size >= 0xffffffff*cardSector || size%cardSector != 0 {
		return nil, fmt.Errorf("card requires a known chip and GPT on a verified 512-byte disk")
	}
	end := size - cardGPTSectors*cardSector
	seen := map[string]bool{}
	var parts []cardPart
	last := int64(0)
	for i, p := range r.Partitions {
		start, err := cardSize(p.Offset, false)
		if len(p.Offset) == 0 && family == "k1" && !production && i > 0 {
			prev := parts[i-1]
			start, err = cardNextOffset(prev.start, prev.size)
		}
		length, err2 := cardSize(p.Size, true)
		if err != nil || err2 != nil || start < last || start >= end || !cardPartName.MatchString(p.Name) || seen[strings.ToLower(p.Name)] {
			return nil, fmt.Errorf("invalid or overlapping card partition %s", p.Name)
		}
		seen[strings.ToLower(p.Name)] = true
		if length == -1 && i == len(r.Partitions)-1 {
			length = end - start
		}
		if length <= 0 || length > end-start {
			return nil, fmt.Errorf("card partition %s does not fit", p.Name)
		}
		v := cardPart{name: p.Name, start: start, size: length, hidden: p.Hidden}
		if production && p.Name == "bootfs" {
			if p.Type != "FAT32" || p.Hidden || p.Holes != "" || i != len(r.Partitions)-1 ||
				json.Unmarshal(p.Image, &v.files) != nil || len(v.files) == 0 || len(v.files) > 256 {
				return nil, fmt.Errorf("production card requires a final FAT32 bootfs file list")
			}
			v.fat = true
		} else {
			if len(p.Image) > 0 && (json.Unmarshal(p.Image, &v.image) != nil || !cardFileName.MatchString(v.image)) {
				return nil, fmt.Errorf("invalid card payload %s", p.Name)
			}
			if v.image == "" && !(family == "k1" && production && p.Name == "env") {
				return nil, fmt.Errorf("missing card payload %s", p.Name)
			}
			if p.Type != "" && !(p.Name == "ESP" && strings.EqualFold(p.Type, "c12a7328-f81f-11d2-ba4b-00a0c93ec93b")) {
				return nil, fmt.Errorf("unsupported card partition type %s", p.Name)
			}
		}
		if p.Name == "fsbl" && start != cardBootAddress(family) {
			return nil, fmt.Errorf("card FSBL offset does not match ROM boot layout")
		}
		if family == "k1" && p.Name == "bootinfo" {
			if i != 0 || start != 0 || v.image != "factory/bootinfo_sd.bin" || (length != 80 && length != 512) ||
				(p.Holes != "" && p.Holes != `{"(80;512)"}`) {
				return nil, fmt.Errorf("invalid K1 SD boot record")
			}
			v.hidden = true
		} else if start < (1+cardGPTSectors)*cardSector || start%cardSector != 0 || length%cardSector != 0 || p.Holes != "" {
			return nil, fmt.Errorf("unaligned card partition or GPT collision: %s", p.Name)
		}
		if family == "k3" && p.Name == "bootinfo" && (start != 1<<20 || v.image != "factory/bootinfo_block.bin") {
			return nil, fmt.Errorf("invalid K3 block boot record")
		}
		if (p.Name == "bootfs" || p.Name == "rootfs" || p.Name == "ESP") && v.hidden {
			return nil, fmt.Errorf("hidden card filesystem %s", p.Name)
		}
		parts = append(parts, v)
		last = start + length
	}
	need := []string{"fsbl", "opensbi", "uboot", "env", "bootinfo", "bootfs"}
	if family == "k3" {
		need = append(need, "esos")
	}
	if !production {
		need = append(need, "rootfs")
	}
	for _, name := range need {
		ok := false
		for _, p := range parts {
			if p.name == name {
				ok = true
			}
		}
		if !ok {
			return nil, fmt.Errorf("incomplete card table: missing %s", name)
		}
	}
	return parts, nil
}

func (pkg *cardPackage) productionFiles(manifest []string, family string) (map[string]cardFragment, error) {
	selected := map[string]bool{}
	add := func(name string) error {
		if !cardFileName.MatchString(name) || selected[name] {
			return fmt.Errorf("invalid or duplicate production file %q", name)
		}
		selected[name] = true
		return nil
	}
	for _, name := range manifest {
		if name != cardTablesPattern {
			if err := add(name); err != nil {
				return nil, err
			}
			continue
		}
		// A single known recipe marker. Do not execute image-supplied regexes.
		for _, file := range pkg.prepared.Files {
			if norTableName.MatchString(file.Name) {
				if err := add(file.Name); err != nil {
					return nil, err
				}
			}
		}
	}
	if !selected[cardSystemTable] || !selected[cardFactoryTable] || len(selected) > 512 {
		return nil, fmt.Errorf("production card is missing its flash or system table")
	}
	names := make([]string, 0, len(selected))
	for name := range selected {
		names = append(names, name)
	}
	sort.Strings(names)
	files := map[string]cardFragment{}
	for _, name := range names {
		if norTableName.MatchString(name) && name != cardFactoryTable {
			t, err := pkg.recipe(name)
			if err != nil {
				return nil, err
			}
			if name == cardSystemTable {
				// These sizes describe the *receiving* disk, not the card.
				receiver, e := parseCardParts(t, family, 0xfffffffe*cardSector, false)
				if e != nil {
					return nil, e
				}
				if e = pkg.checkBootParts(receiver, family); e != nil {
					return nil, e
				}
			} else if t.Format != "mtd" && t.Format != "gpt" {
				return nil, fmt.Errorf("unsupported production table %s", name)
			}
			for _, p := range t.Partitions {
				if len(p.Image) == 0 {
					continue
				}
				var file string
				if json.Unmarshal(p.Image, &file) != nil {
					return nil, fmt.Errorf("invalid image in production table %s", name)
				}
				// K1 SD bootinfo is embedded in sector zero of the carrier.
				// The subsequent eMMC boot operation has its own boot record.
				if family == "k1" && name == cardSystemTable && p.Name == "bootinfo" && file == "factory/bootinfo_sd.bin" && selected["factory/bootinfo_emmc.bin"] {
					continue
				}
				if !selected[file] {
					return nil, fmt.Errorf("production file list does not cover %s in %s", p.Name, name)
				}
			}
		}
		payload, err := pkg.file(name)
		if err != nil {
			return nil, err
		}
		files[name] = cardFragment{file: payload.Path, size: payload.Size}
	}
	return files, nil
}

// Require an internally consistent boot chain before creating a write plan.
// A correct download checksum cannot catch a bundle with the wrong boot
// device record, mismatched FSBL location or an unrelated FSBL payload.
func (pkg *cardPackage) checkBootParts(parts []cardPart, chip string) error {
	for _, part := range parts {
		switch part.name {
		case "bootfs":
			if part.fat {
				continue
			} // An explicitly requested production card.
			payload, e := pkg.file(part.image)
			if e != nil {
				return e
			}
			f, e := os.Open(payload.Path)
			if e != nil {
				return e
			}
			e = checkBootVolume(f, 0, payload.Size)
			f.Close()
			if e != nil {
				return e
			}
		case "bootinfo":
			b, e := pkg.small(part.image, 128<<10)
			if e != nil || !validCardBootRecord(b, chip) || chip == "k1" && len(b) != 80 {
				return fmt.Errorf("invalid boot record for %s card", chip)
			}
		case "fsbl":
			b, e := pkg.small(part.image, min(part.size, int64(1<<20)))
			if e != nil || !bytes.HasPrefix(b, []byte(cardFSBLMagic)) {
				return fmt.Errorf("invalid FSBL for %s card", chip)
			}
		}
	}
	return nil
}

func cardLayout(req Request, media cardDisk, prep *ImagePreparation) ([]cardRegion, error) {
	if prep != nil && (prep.ImageType == archivedCard || prep.ImageType == "payload" || prep.ImageType == "payload.gz") {
		return cardImageLayout(req, media, prep)
	}
	if prep == nil || prep.ImageType != "package" {
		return nil, fmt.Errorf("select a complete card package with fastboot.yaml")
	}
	pkg := cardPackage{prepared: prep, files: map[string]Write{}}
	if _, err := pkg.small("fastboot.yaml", 1<<20); err != nil {
		return nil, err
	}
	recipe, err := config.LoadFlashYAML(prep.Root)
	if err != nil {
		return nil, err
	}
	if err = checkAutomaticPackageFamily(req.Profile, recipe.Support); err != nil {
		return nil, err
	}
	production := req.Mode == cardProduction
	table := cardSystemTable
	if production {
		table = cardFactoryTable
	} else if req.Mode != cardBoot {
		return nil, fmt.Errorf("choose a card type")
	}
	t, err := pkg.recipe(table)
	if err != nil {
		return nil, err
	}
	parts, err := parseCardParts(t, req.Profile.ChipFamily, media.Size, production)
	if err != nil {
		return nil, err
	}
	if err = pkg.checkBootParts(parts, req.Profile.ChipFamily); err != nil {
		return nil, err
	}
	seed := media.ID + "/" + prep.ArtifactSHA256 + "/" + req.Mode
	var bootinfo []byte
	var regions []cardRegion
	for _, p := range parts {
		if p.start == 0 {
			bootinfo, err = pkg.small(p.image, 80)
			if err != nil {
				return nil, err
			}
			continue
		}
		r := cardRegion{name: p.name, kind: "partition", offset: p.start, capacity: p.size}
		switch {
		case p.fat:
			files, e := pkg.productionFiles(p.files, req.Profile.ChipFamily)
			if e != nil {
				return nil, e
			}
			r.kind = "fat32"
			r.data, err = cardFAT(p.start, p.size, seed, files)
			if err != nil {
				return nil, err
			}
		case p.image == "":
			// The K1 production table reserves an empty environment. Old
			// environment variables must not survive from a prior card.
			if p.size > 1<<20 {
				return nil, fmt.Errorf("unexpected environment size")
			}
			r.data = []cardFragment{{size: p.size}}
		default:
			file, err := pkg.file(p.image)
			if err != nil {
				return nil, err
			}
			if p.hidden {
				r.kind = "boot-region"
			}
			r.data = []cardFragment{{file: file.Path, size: file.Size}}
			if pad := cardRound(file.Size, cardSector) - file.Size; pad > 0 {
				r.data = append(r.data, cardFragment{size: pad})
			}
		}
		if r.length() <= 0 || r.length() > p.size {
			return nil, fmt.Errorf("payload exceeds %s capacity", p.name)
		}
		regions = append(regions, r)
	}
	gpt, err := cardGPT(media.Size, seed, parts, bootinfo)
	if err != nil {
		return nil, err
	}
	// Validate the prepared receipt against actual payloads, independently
	// of mtime. Recheck each chunk against this plan before transferring it.
	for _, file := range pkg.files {
		if sum, n, err := HashFile(file.Path); err != nil || n != file.Size || sum != file.SHA256 {
			return nil, fmt.Errorf("card payload changed")
		}
	}
	return append(regions, gpt...), nil
}
