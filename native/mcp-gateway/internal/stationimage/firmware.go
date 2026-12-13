package stationimage

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const maxFirmware = 16 << 20

var firmwareBanner = map[string][]*regexp.Regexp{
	"opensbi": {regexp.MustCompile(`OpenSBI v[0-9][A-Za-z0-9_.+~-]{1,100}`)},
	"uboot":   {regexp.MustCompile(`U-Boot [0-9][A-Za-z0-9_.+~-]{1,100}`), regexp.MustCompile(`EDK II (?:v|version[ :=]+)[0-9][A-Za-z0-9_.+~-]{1,100}`)},
	"fsbl":    {regexp.MustCompile(`U-Boot SPL [0-9][A-Za-z0-9_.+~-]{1,100}`), regexp.MustCompile(`U-Boot [0-9][A-Za-z0-9_.+~-]{1,100}`)},
	"esos":    {regexp.MustCompile(`ESOS (?:v|version[ :=]+)[0-9][A-Za-z0-9_.+~-]{1,100}`)},
}
var (
	sbiBuild = regexp.MustCompile(`\x00([A-Za-z0-9_.+~-]{1,100})\x00{1,16}\nOpenSBI %s\n`)
	gitSHA   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	esosID   = regexp.MustCompile(`^([a-z0-9_]{1,32}:[0-9a-f]{12})\x00`)
	edkID    = regexp.MustCompile(`S\x00P\x00A\x00C\x00E\x00M\x00I\x00T\x00\x00\x00([0-9]\x00(?:[0-9A-Za-z.+~_-]\x00){0,63})\x00\x00`)
)

func uniqueVersions(v []Doc) []Doc {
	out := []Doc{}
	seen := map[any]bool{}
	for _, doc := range v {
		if seen[doc["value"]] {
			continue
		}
		out = append(out, doc)
		seen[doc["value"]] = true
		if len(out) == 8 {
			break
		}
	}
	return out
}
func (p payload) buildIDs(part string, budget *int64) []Doc {
	var found []Doc
	add := func(label string) Doc {
		doc := Doc{"value": label, "source": "build-identity"}
		if p.name != "" {
			doc["image"] = p.name
		}
		found = append(found, doc)
		return doc
	}
	b := p.data
	switch part {
	case "esos":
		for i := 0; i+68 <= len(b) && len(found) < 8; i += 256 {
			if m := esosID.FindSubmatch(b[i : i+64]); m != nil && len(bytes.Trim(b[i+len(m[0]):i+64], "\x00")) == 0 {
				name := string(m[1])
				if id := u32(b, i+64); id != 0 {
					name += fmt.Sprintf(";version=%d", id)
				}
				add(name)
			}
		}
	case "opensbi":
		release := ""
		generic := append([]byte("Generic"), make([]byte, 57)...)
		for pos := 8; pos < len(b); {
			n := bytes.Index(b[pos:], generic)
			if n < 0 {
				break
			}
			v := u32(b, pos+n-8)
			if v>>16 < 16 && v&0xffff < 100 {
				release = fmt.Sprintf("OpenSBI v%d.%d", v>>16, v&0xffff)
				break
			}
			pos += n + len(generic)
		}
		if m := sbiBuild.FindSubmatch(b); m != nil {
			build := string(m[1])
			short := build
			if gitSHA.MatchString(build) {
				short = build[:12]
			}
			if release == "" {
				release = "OpenSBI"
			}
			add(release + " " + short)["build"] = build
		} else if release != "" {
			add(release)
		}
	case "uboot":
		guid := []byte("\x98\x58\x4e\xee\x14\x39\x59\x42\x9d\x6e\xdc\x7b\xd7\x94\x03\xcf")
		for pos, attempts := 4, 0; pos+18 <= len(b) && len(found) < 8 && *budget > 0 && attempts < 64; attempts++ {
			n := bytes.Index(b[pos:], guid)
			if n < 0 {
				break
			}
			header := pos + n - 4
			pos += n + 16
			if pos+2 > len(b) || b[header+3] != 2 {
				continue
			}
			size := int(u32(b, header) & 0xffffff)
			offset := int(u16(b, pos))
			if offset < 24 || offset >= size || size > len(b)-header {
				continue
			}
			data, err := decompress(b[header+offset:header+size], "lzma", *budget+1)
			*budget -= int64(len(data))
			if err != nil || *budget < 0 {
				continue
			}
			for _, m := range edkID.FindAllSubmatch(data, 8) {
				add("EDK2 " + wide(m[1]))
			}
		}
	}
	return found
}
func Firmware(data []byte, part string) Doc {
	out := Doc{"size": len(data), "format": "raw", "version": nil, "version_state": "unknown", "versions": []Doc{}}
	if len(data) > maxFirmware {
		out["version_state"] = "invalid-format"
		return out
	}
	out["sha256"] = fmt.Sprintf("%x", sha256.Sum256(data))
	if part == "env" || part == "bootinfo" {
		out["format"], out["version_state"] = "board-configuration", "not-applicable"
		if part == "env" {
			out["format"] = "uboot-environment"
		}
		return out
	}
	if len(bytes.Trim(data, "\xff")) == 0 {
		out["format"], out["version_state"] = "empty", "empty"
		return out
	}
	var versions []Doc
	images := []payload{{"", data}}
	remaining := int64(64 << 20)
	if bytes.HasPrefix(data, []byte("\xd0\x0d\xfe\xed")) {
		out["format"] = "fit"
		f, e := parseFIT(data)
		if e != nil {
			out["version_state"] = "invalid-format"
			return out
		}
		out["image_bytes"] = f.total
		for _, p := range f.props {
			if p.node != "" && !p.image() {
				continue
			}
			switch p.name {
			case "version", "firmware-version", "fw-version", "build-version":
				v := fitText(p.raw)
				if v == "" && len(p.raw) == 4 {
					v = fmt.Sprintf("0x%08x", be(p.raw, 0))
				}
				if v != "" {
					node := p.node
					if node == "" {
						node = "/"
					}
					versions = append(versions, Doc{"value": v, "source": "fit-property", "field": node + ":" + p.name})
				}
			case "description":
				if desc := fitText(p.raw); p.node == "" && desc != "" {
					out["description"] = desc
				}
			case "timestamp":
				if p.node == "" && len(p.raw) == 4 {
					if v := be(p.raw, 0); v >= 946684800 && v <= 4102444800 {
						out["built_at"] = time.Unix(int64(v), 0).UTC().Format("2006-01-02T15:04:05-07:00")
					}
				}
			}
		}
		images = nil
		if firmwareBanner[part] != nil {
			images = f.images()
			remaining = f.remaining
		}
	}
	for _, re := range firmwareBanner[part] {
		for _, img := range images {
			for _, loc := range re.FindAllIndex(img.data, 8) {
				version := Doc{"value": string(img.data[loc[0]:loc[1]]), "source": "embedded-banner", "offset": loc[0]}
				if img.name != "" {
					version["image"] = img.name
				}
				versions = append(versions, version)
				if len(versions) >= 8 {
					break
				}
			}
		}
		if len(versions) > 0 {
			break
		}
	}
	for _, img := range images {
		if part != "uboot" || len(versions) == 0 {
			versions = append(versions, img.buildIDs(part, &remaining)...)
		}
	}
	versions = uniqueVersions(versions)
	out["versions"] = versions
	if len(versions) > 0 {
		out["version_state"] = "identified"
		if len(versions) > 1 {
			out["version_state"] = "multiple"
		}
		var labels []string
		for _, v := range versions {
			labels = append(labels, v["value"].(string))
		}
		out["version"] = strings.Join(labels, " / ")
	}
	return out
}
