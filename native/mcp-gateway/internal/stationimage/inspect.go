package stationimage

import (
	"bytes"
	"compress/gzip"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

var (
	kernelFile    = regexp.MustCompile(`^(vmlinuz|vmlinux|Image)(-[0-9][A-Za-z0-9._+~-]{0,100})?(\.gz)?$`)
	moduleName    = regexp.MustCompile(`^[0-9][A-Za-z0-9._+~-]{0,100}$`)
	kernelBanner  = regexp.MustCompile(`Linux version ([0-9][A-Za-z0-9._+~-]{0,100}) \(`)
	grubVersion   = regexp.MustCompile(`GNU GRUB  version %s\x00+([0-9][A-Za-z0-9._+~:-]{0,60})\x00`)
	loaderVersion = regexp.MustCompile(`#### LoaderInfo: (systemd-boot [0-9][A-Za-z0-9._+~-]{0,60}) ####`)
	bootVersion   = regexp.MustCompile(`U-Boot (SPL )?[0-9][A-Za-z0-9._+~-]{1,60}`)
	cleanID       = regexp.MustCompile(`[^a-z0-9_-]`)
	configEntry   = regexp.MustCompile(`^(?:(?i:linux|kernel)\s+(\S+)|knl_name=(\S+)|menuentry\s+['"]([^'"]{1,120})['"]|search\s.*--fs-uuid\s+(?:--set=\S+\s+)?([0-9A-Fa-f-]{9,36})|search\.fs_uuid\s+([0-9A-Fa-f-]{9,36})|search\.fs_label\s+(\S{1,64}))`)
	envName       = regexp.MustCompile(`^env_[A-Za-z0-9_-]{1,40}\.txt$`)
)

func decompress(b []byte, kind string, limit int64) ([]byte, error) {
	stream := bytes.NewReader(b)
	var r io.Reader
	var e error
	switch kind {
	case "gzip":
		var gz *gzip.Reader
		if gz, e = gzip.NewReader(stream); e == nil {
			defer gz.Close()
			r = gz
		}
	case "xz":
		r, e = (xz.ReaderConfig{DictCap: 32 << 20}).NewReader(stream)
	case "lzma":
		r, e = (lzma.ReaderConfig{DictCap: 32 << 20}).NewReader(stream)
	default:
		return nil, errImage
	}
	if e != nil {
		return nil, e
	}
	return io.ReadAll(io.LimitReader(r, limit))
}
func kernel(b []byte, limit int64) string {
	var e error
	switch {
	case len(b) >= 32 && string(b[:2]) == "MZ" && string(b[4:8]) == "zimg":
		start, n := u32(b, 8), u32(b, 12)
		if start+n > int64(len(b)) {
			return ""
		}
		b, e = decompress(b[start:start+n], text(b[24:32]), limit)
	case bytes.HasPrefix(b, []byte("\x1f\x8b")):
		b, e = decompress(b, "gzip", limit)
	case bytes.HasPrefix(b, []byte("\xd0\x0d\xfe\xed")):
		fit, e := parseFIT(b)
		if e != nil {
			return ""
		}
		for _, img := range fit.images() {
			if match := kernelBanner.FindSubmatch(img.data); match != nil {
				return string(match[1])
			}
		}
		return ""
	}
	if e == nil {
		if m := kernelBanner.FindSubmatch(b); m != nil {
			return string(m[1])
		}
	}
	return ""
}
func bootLoader(b []byte) string {
	if m := grubVersion.FindSubmatch(b); m != nil {
		return "GRUB " + string(m[1])
	}
	if m := loaderVersion.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return string(bootVersion.Find(b))
}
func osRelease(raw []byte) map[string]string {
	fields := map[string]string{}
	for i, line := range strings.SplitN(strings.ToValidUTF8(string(raw), "�"), "\n", 201) {
		if i >= 200 {
			break
		}
		k, v, _ := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		switch k {
		case "PRETTY_NAME", "NAME", "ID", "VERSION_ID", "VERSION", "VERSION_CODENAME", "BUILD_ID", "IMAGE_ID", "IMAGE_VERSION", "VARIANT", "DEBIAN_VERSION_FULL":
			v = strings.TrimSpace(v)
			if len(v) > 1 && v[0] == v[len(v)-1] && (v[0] == '"' || v[0] == '\'') {
				v = v[1 : len(v)-1]
			}
			if v != "" && text([]byte(v)) == v {
				fields[strings.ToLower(k)] = v
			}
		}
	}
	return fields
}
func osVersion(f *filesystem, out Doc) string {
	for _, file := range []string{"etc/os-release", "usr/lib/os-release"} {
		fields := osRelease(f.read(file, SmallFile))
		if len(fields) == 0 {
			continue
		}
		if id := cleanID.ReplaceAllString(fields["id"], ""); id != "" {
			extra := text(f.read("etc/"+id+"_version", 256))
			if extra != "" && extra != fields["version_id"] && extra != fields["debian_version_full"] {
				fields["build"] = extra
			}
		}
		out["os"] = fields
		name := fields["pretty_name"]
		if name == "" {
			name = strings.TrimSpace(fields["name"] + " " + fields["version"])
		}
		for _, k := range []string{"debian_version_full", "image_version", "build_id", "build"} {
			if detail := fields[k]; detail != "" {
				if !strings.Contains(name, detail) {
					name += " · " + detail
				}
				break
			}
		}
		return name
	}
	return ""
}
func inspectBoot(f *filesystem, out Doc, limit int64) (string, string) {
	boot := Doc{}
	entries, configs, efi := []string{}, []string{}, []string{}
	config := func(file string, n int64) {
		b := f.read(file, n)
		if len(b) == 0 {
			return
		}
		found := false
		for i, line := range strings.SplitN(string(b), "\n", 2001) {
			if len(entries) == 8 || i == 2000 {
				break
			}
			m := configEntry.FindStringSubmatch(strings.TrimSpace(line))
			if m == nil {
				continue
			}
			for idx, value := range m[1:] {
				if value == "" || text([]byte(value)) != value {
					continue
				}
				switch idx {
				case 3, 4:
					value = "root UUID " + value
				case 5:
					value = "root label " + value
				}
				if !slices.Contains(entries, value) {
					entries = append(entries, value)
				}
				found = true
			}
		}
		if found && len(configs) < 16 {
			configs = append(configs, "/"+file)
		}
	}
	for _, file := range []string{"extlinux/extlinux.conf", "boot/extlinux/extlinux.conf", "boot/grub/grub.cfg", "grub/grub.cfg", "EFI/BOOT/grub.cfg", "EFI/debian/grub.cfg", "EFI/ubuntu/grub.cfg"} {
		config(file, 1<<20)
	}
	for _, n := range f.list("") {
		if !n.dir && envName.MatchString(n.name) {
			config(n.name, 64<<10)
		}
	}
	if len(configs) > 0 {
		boot["configs"] = configs
	}
	for _, vendor := range f.list("EFI") {
		if !vendor.dir {
			continue
		}
		if len(efi) >= 8 {
			break
		}
		for _, file := range f.list("EFI/" + vendor.name) {
			if !file.dir && strings.HasSuffix(strings.ToLower(file.name), ".efi") {
				efi = append(efi, "/EFI/"+vendor.name+"/"+file.name)
				if len(efi) >= 8 {
					break
				}
			}
		}
	}
	loader, src := "", ""
	if len(efi) > 0 {
		boot["efi"] = efi
		for _, file := range efi[:min(4, len(efi))] {
			if tag := bootLoader(f.read(file[1:], min(limit, 16<<20))); tag != "" {
				loader, src = tag, file
				boot["loader"] = tag
				break
			}
		}
	}
	if len(boot) > 0 {
		boot["entries"] = entries
		out["boot"] = boot
	}
	return loader, src
}
func inspectFS(f *filesystem, out Doc, metadata bool) []Doc {
	fs := Doc{"type": f.kind}
	if f.label != "" {
		fs["label"] = f.label
	}
	if f.uuid != "" {
		fs["uuid"] = f.uuid
	}
	m := Doc{"filesystem": fs}
	versions := []Doc{}
	if v := osVersion(f, m); v != "" {
		versions = append(versions, Doc{"source": "os-release", "value": v})
	}
	limit := int64(maxKernel)
	if metadata {
		limit = 1 << 20
	}
	kernels := []Doc{}
	seen := map[string]bool{}
	for _, dir := range []string{"", "boot"} {
		var files []string
		for _, n := range f.list(dir) {
			if !n.dir && kernelFile.MatchString(n.name) {
				files = append(files, n.name)
			}
		}
		slices.Sort(files)
		for _, name := range files[max(0, len(files)-3):] {
			file := path.Join(dir, name)
			if release := kernel(f.read(file, limit), limit); release != "" && !seen[release] {
				kernels = append(kernels, Doc{"file": "/" + file, "release": release, "source": "kernel-banner"})
				seen[release] = true
			}
		}
	}
	modules := map[string]bool{}
	for _, dir := range []string{"usr/lib/modules", "lib/modules"} {
		for _, entry := range f.list(dir) {
			if entry.dir && moduleName.MatchString(entry.name) {
				modules[entry.name] = true
			}
		}
	}
	names := slices.Sorted(maps.Keys(modules))
	if len(names) > 0 {
		m["kernel_modules"] = names[:min(8, len(names))]
	}
	if len(kernels) > 0 {
		m["kernels"] = kernels
		if len(versions) == 0 {
			for _, k := range kernels {
				versions = append(versions, Doc{"source": "kernel-banner", "value": "Linux " + k["release"].(string)})
			}
		}
	} else if len(versions) == 0 && len(names) > 0 {
		versions = append(versions, Doc{"source": "module-directory", "value": "Linux " + names[len(names)-1]})
	}
	if loader, src := inspectBoot(f, m, limit); loader != "" && len(versions) == 0 {
		versions = append(versions, Doc{"source": "bootloader", "value": loader, "file": src})
	}
	if f.bad {
		out["filesystem"], out["versions"], out["unreadable"] = Doc{"type": f.kind}, []Doc{}, true
		return nil
	}
	maps.Copy(out, m)
	out["versions"] = versions
	return versions
}
