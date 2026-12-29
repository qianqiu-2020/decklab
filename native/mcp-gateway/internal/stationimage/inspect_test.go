package stationimage

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T) []byte {
	t.Helper()
	f, e := os.Open("../../../../tests/fixtures/os-disk.img.gz")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	reader, e := gzip.NewReader(f)
	if e != nil {
		t.Fatal(e)
	}
	defer reader.Close()
	img, e := io.ReadAll(io.LimitReader(reader, 17<<20))
	if e != nil || len(img) != 16<<20 {
		t.Fatal(e, len(img))
	}
	return img
}

func TestKernelBannerBuild(t *testing.T) {
	const release = "6.12.3-test+"
	const banner = "Linux version " + release + " (fixture) (gcc (test) 14.1) "
	const short = banner + "#7 SMP\n"
	const date = "Mon Mar  4 05:06:07 UTC 2024"
	noBuild := kernelVersion{release: release}
	first := kernelVersion{release, "#7", "SMP"}
	full := kernelVersion{release, "#7", "SMP " + date}
	for _, test := range []struct {
		name, data string
		want       kernelVersion
	}{
		{"complete second", short + banner + "#7 SMP " + date + "\n", full},
		{"complete first", banner + "#7 SMP " + date + "\x00" + short, full},
		{"different build", short + banner + "#70 SMP " + date + "\n", first},
		{"different release", short + "Linux version 6.12.4 (fixture) #7 SMP " + date + "\n", first},
		{"different flags", short + banner + "#7 SMPX " + date + "\n", first},
		{"distro", banner + "#29~24.04.1-Ubuntu SMP PREEMPT_DYNAMIC\r\n", kernelVersion{release, "#29~24.04.1-Ubuntu", "SMP PREEMPT_DYNAMIC"}},
		{"number only", banner + "#7\x00", kernelVersion{release, "#7", ""}},
		{"legacy", banner + "\n", noBuild},
		{"across lines", banner + "\n#7 SMP\x00", noBuild},
		{"merged lines", banner + "Linux version 6.12.4 (fixture) #7 SMP\n", noBuild},
		{"cut by limit", banner + "#7.1.", noBuild},
		{"invalid number", banner + "#7?\n", noBuild},
		{"bad data", banner + "#7 <invalid>\n", noBuild},
		{"long line", banner + strings.Repeat("a", 1024) + ") #7\n", noBuild},
		{"filename only", "/boot/vmlinuz-" + release, kernelVersion{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := kernel([]byte(test.data), 1<<20); got != test.want {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestKernelBuildContainers(t *testing.T) {
	const banner = "Linux version 6.12.1 (fixture) (gcc) #2.8 SMP"
	want := kernelVersion{"6.12.1", "#2.8", "SMP"}
	t.Run("zboot", func(t *testing.T) {
		var image bytes.Buffer
		image.Write(make([]byte, 32))
		gz := gzip.NewWriter(&image)
		if _, err := io.WriteString(gz, banner+"\n"); err != nil || gz.Close() != nil {
			t.Fatal("gzip fixture")
		}
		b := image.Bytes()
		copy(b, "MZ")
		copy(b[4:], "zimg")
		binary.LittleEndian.PutUint32(b[8:], 32)
		binary.LittleEndian.PutUint32(b[12:], uint32(len(b)-32))
		copy(b[24:], "gzip")
		if got := kernel(b, 1<<20); got != want {
			t.Fatal(got)
		}
	})
	t.Run("fit", func(t *testing.T) {
		dtc, err := exec.LookPath("dtc")
		if err != nil {
			t.Skip("dtc required to generate a FIT image")
		}
		cmd := exec.CommandContext(t.Context(), dtc, "-I", "dts", "-O", "dtb", "-")
		cmd.Stdin = strings.NewReader(`/dts-v1/; / { images { kernel { data = "` + banner + `"; }; }; };`)
		b, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := kernel(b, 1<<20); got != want {
			t.Fatal(got)
		}
	})
}

func TestKernelBuildsSharingRelease(t *testing.T) {
	files := []node{{name: "Image", size: 128}, {name: "vmlinux", size: 128}, {name: "vmlinuz", size: 128}}
	fs := &filesystem{
		lookup: func(path string) (node, bool) {
			for _, file := range files {
				if file.name == path {
					return file, true
				}
			}
			return node{dir: true}, path == ""
		},
		children: func(node) []node { return files },
		data: func(n node, _ int64) []byte {
			build := "#5.2"
			if n.name == "Image" {
				build = "#5.1"
			}
			return []byte("Linux version 6.12.1 (fixture) " + build + " SMP\n")
		},
	}
	for _, quick := range []bool{true, false} {
		version := inspectFS(fs, Doc{}, quick)
		if len(version) != 2 || version[0]["value"] != "Linux 6.12.1 #5.1" || version[1]["value"] != "Linux 6.12.1 #5.2" {
			t.Fatalf("quick=%v: %v", quick, version)
		}
	}
}

func TestImageMetadata(t *testing.T) {
	img := fixture(t)
	d, e := Inspect(bytes.NewReader(img), int64(len(img)), false, 0)
	if e != nil || d["format"] != "gpt" || d["version"] != "Bianbu 2.3.5 · 20260908194336" {
		t.Fatal(d, e)
	}
	b, _ := json.Marshal(d)
	if bytes.Contains(b, []byte("do-not-show")) {
		t.Fatal("unexpected field in os metadata")
	}
	parts := map[any]Doc{}
	for _, part := range d["partitions"].([]Doc) {
		parts[part["name"]] = part
	}
	esp, root := parts["EFI System"], parts["rootfs"]
	if esp["type"] != "EFI System Partition" || esp["boot"].(Doc)["loader"] != "GRUB 2.12-9+deb13u2" ||
		root["kernels"].([]Doc)[0]["release"] != "6.6.63" || parts["opensbi"]["content"].(Doc)["version"] != "OpenSBI v1.6" {
		t.Fatal(d)
	}
	if _, e := Inspect(bytes.NewReader(img), int64(len(img)), false, 16<<10); !errors.Is(e, ErrBudget) {
		t.Fatalf("limit: %v", e)
	}
	files, e := FATFiles(bytes.NewReader(img[2<<20:6<<20]), 4<<20, map[string]int64{"EFI/BOOT/grub.cfg": 65536})
	if e != nil || len(files["EFI/BOOT/grub.cfg"]) == 0 {
		t.Fatal(e)
	}
	if _, e = FATFiles(bytes.NewReader(img[2<<20:6<<20]), 4<<20, map[string]int64{"EFI/BOOT/grub.cfg": 2}); e == nil {
		t.Fatal("oversized file")
	}
}
func TestSparseMetadata(t *testing.T) {
	raw := fixture(t)[6<<20 : 14<<20]
	h := make([]byte, 40)
	for k, v := range map[int]uint32{0: 0xed26ff3a, 4: 1, 8: 12<<16 | 28, 12: 4096, 16: uint32(len(raw) / 4096), 20: 1, 28: 0xcac1, 32: uint32(len(raw) / 4096), 36: uint32(len(raw) + 12)} {
		binary.LittleEndian.PutUint32(h[k:], v)
	}
	data := append(h, raw...)
	image, e := Inspect(bytes.NewReader(data), int64(len(data)), true, 8<<20)
	if e != nil || image["sparse"] != true || image["format"] != "ext4" || image["version"] != "Bianbu 2.3.5 · 20260908194336" {
		t.Fatal(image, e)
	}
	for _, b := range [][]byte{raw, data} {
		const name = "etc/bianbu_version"
		files, err := ExtFiles(bytes.NewReader(b), int64(len(b)), map[string]int64{name: 128})
		if err != nil || strings.TrimSpace(string(files[name])) != "20260908194336" {
			t.Fatal("bounded ext read", err)
		}
		for _, limits := range []map[string]int64{{name: 4}, {name: SmallFile + 1}, {"missing-file": 80}} {
			if _, err := ExtFiles(bytes.NewReader(b), int64(len(b)), limits); err == nil {
				t.Error("read a missing or oversized ext file")
			}
		}
	}
	data[28] = 0
	image, e = Inspect(bytes.NewReader(data), int64(len(data)), false, 0)
	if e != nil || image["version_state"] != "invalid-format" {
		t.Fatal(image, e)
	}
}
func TestTruncatedDiskHeader(t *testing.T) {
	for _, tc := range []struct {
		data          []byte
		format, state string
	}{
		{nil, "raw", "invalid-format"},
		{make([]byte, 511), "raw", "invalid-format"},
		{make([]byte, 512), "raw", "unknown"},
		{[]byte{0x1f, 0x8b}, "compressed", "unknown"},
	} {
		for _, metadata := range []bool{true, false} {
			doc, err := Inspect(bytes.NewReader(tc.data), int64(len(tc.data)), metadata, 0)
			if err != nil || doc["format"] != tc.format || doc["version_state"] != tc.state {
				t.Errorf("%d bytes, metadata=%v: %v, %v", len(tc.data), metadata, doc, err)
			}
		}
	}
}

func TestMetadataBounds(t *testing.T) {
	d := fixture(t)
	r := rand.New(rand.NewPCG(10, 23))
	for range 150 {
		b := d[:r.IntN(len(d))]
		for range 40 {
			if len(b) > 0 {
				b[r.IntN(min(65536, len(b)))] = byte(r.Uint32())
			}
		}
		_, e := Inspect(bytes.NewReader(b), int64(len(b)), true, 8<<20)
		if e != nil && !errors.Is(e, ErrBudget) {
			t.Error(e)
		}
	}
}
func TestFirmwarePrivacy(t *testing.T) {
	for _, part := range []string{"env", "bootinfo"} {
		payload, _ := json.Marshal(Firmware([]byte("U-Boot 2025.01 do-not-show"), part))
		if bytes.Contains(payload, []byte("do-not-show")) || bytes.Contains(payload, []byte("2025.01")) {
			t.Fatal("leaked environment bytes")
		}
	}
	if v := Firmware([]byte("\xd0\x0d\xfe\xed U-Boot 2025.01"), "uboot"); v["version_state"] != "invalid-format" || v["version"] != nil {
		t.Fatal(v)
	}
}

// Optional outputs of the Python reference. Files are test data, never paths
// from a device or an upload.
func TestReferenceImages(t *testing.T) {
	dir := os.Getenv("DECKLAB_TEST_IMAGE_VECTORS")
	if dir == "" {
		t.Skip("reference fixture not requested")
	}
	paths, e := filepath.Glob(filepath.Join(dir, "*.json"))
	if e != nil || len(paths) < 10 {
		t.Fatal(e)
	}
	for _, p := range paths {
		t.Run(filepath.Base(p), func(t *testing.T) {
			var v struct {
				Kind, Part string
				Doc        Doc
				Metadata   bool
			}
			b, e := os.ReadFile(p)
			if e != nil || json.Unmarshal(b, &v) != nil {
				t.Fatal("invalid expectation")
			}
			b, e = os.ReadFile(strings.TrimSuffix(p, ".json") + ".bin")
			if e != nil {
				t.Fatal(e)
			}
			var reply Doc
			if v.Kind == "disk" {
				reply, e = Inspect(bytes.NewReader(b), int64(len(b)), v.Metadata, 0)
			} else {
				reply = Firmware(b, v.Part)
			}
			if e != nil {
				t.Fatal(e)
			}
			var normalized Doc
			enc, e := json.Marshal(reply)
			if e != nil || json.Unmarshal(enc, &normalized) != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(v.Doc, normalized) {
				for k, x := range v.Doc {
					if !reflect.DeepEqual(x, normalized[k]) {
						t.Errorf("different %s", k)
					}
				}
				t.Error("response differs")
			}
		})
	}
}
