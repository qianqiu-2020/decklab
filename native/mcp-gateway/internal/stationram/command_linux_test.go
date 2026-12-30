package stationram

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineRAMInputs(t *testing.T) {
	dir := t.TempDir()
	input, output := filepath.Join(dir, "image.tar"), filepath.Join(dir, "existing")
	if e := os.WriteFile(input, []byte("not an archive"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(output, 0700); e != nil {
		t.Fatal(e)
	}
	args := []string{"--board-model", K3Model, "--ram-bytes", "32000000000", "--output", output}
	for _, extra := range [][]string{{input}, {"--expected-sha256", "wrong", input}, {"--board-model", "unknown", input}, {"--ram-bytes", "65536", input}, {dir}} {
		if e := Run(t.Context(), append(args, extra...), io.Discard); e == nil {
			t.Fatal("accepted invalid input", extra)
		}
	}
	if entries, e := os.ReadDir(output); e != nil || len(entries) != 0 {
		t.Fatal("modified existing output")
	}
}

func TestPrivateCompressionToolsRequireBothNames(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "ramboot-tools")
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"lz4", "lz4cat"} {
		if e := os.WriteFile(filepath.Join(root, name), []byte("#!/bin/sh\nexit 0\n"), 0700); e != nil {
			t.Fatal(e)
		}
		if strings.HasPrefix(toolPath(dir), root+":") != (name == "lz4cat") {
			t.Fatal(name)
		}
	}
}

func TestInitrdWithoutDebianTools(t *testing.T) {
	dir := t.TempDir()
	b := builder{ctx: t.Context(), dir: dir, toolPath: dir}
	valid := fixtureCompress(t, fixtureCPIO(t, "init", "scripts/local"), "gzip")
	if e := b.validateInitrd(valid, false); e != nil {
		t.Fatal(e)
	}
	for _, bad := range [][]byte{valid[:len(valid)/2], fixtureCPIO(t, "init")} {
		if e := b.validateInitrd(bad, false); e == nil {
			t.Fatal("invalid initrd was accepted")
		}
	}
	if e := os.WriteFile(b.p("lsinitramfs"), []byte("#!/bin/sh\nexit 1\n"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := b.validateInitrd(valid, false); e == nil {
		t.Fatal("ignored installed reader failure")
	}
}

func TestRAMDeviceTreeProfiles(t *testing.T) {
	dir := t.TempDir()
	b := builder{ctx: t.Context(), dir: dir, toolPath: dir}
	write := func(name, body string) {
		t.Helper()
		if e := os.WriteFile(b.p(name), []byte(body), 0700); e != nil {
			t.Fatal(e)
		}
	}
	write("fdtget", `#!/bin/sh
case "$1" in
 -l) [ -e no-chosen ] || echo chosen; echo soc ;;
 -p) echo "bootargs stdout-path linux,uefi-system-table" ;;
 *) case "$7" in
  model) echo "SpacemiT K3 Pico ITX" ;;
  status) if [ -e disabled ]; then echo disabled; else echo okay; fi ;;
  compatible) if [ "$6" = "/" ]; then echo spacemit,k3; [ -e pico ] && echo spacemit,k3-pico-itx; else echo spacemit,k1-x-rproc; fi ;;
 esac ;;
esac
exit 0
`)
	write("fdtput", `#!/bin/sh
echo "$*" >> edits
if [ "$6" = disabled ]; then : > disabled; fi
exit 0
`)
	if b.matchesTree("board", K3Model) {
		t.Fatal("missing board compatible")
	}
	write("pico", "")
	if !b.matchesTree("board", K3Model) {
		t.Fatal("Pico model variant rejected")
	}
	if _, limits, e := b.k1Tree("board", "bianbu", k1June); e != nil || len(limits) != 0 {
		t.Fatal(e)
	}
	before, e := os.ReadFile(b.p("edits"))
	if e != nil || string(before) != "-d board /chosen bootargs\n-d board /chosen linux,uefi-system-table\n" {
		t.Fatal("unexpected tree changes", string(before))
	}
	write("no-chosen", "")
	if _, _, e = b.k1Tree("board", "debian", ""); e != nil {
		t.Fatal(e)
	}
	if _, _, e = b.k1Tree("board", "bianbu", strings.Repeat("0", 64)); e == nil {
		t.Fatal("unknown image accepted")
	}
	if after, e := os.ReadFile(b.p("edits")); e != nil || !bytes.Equal(before, after) {
		t.Fatal("unexpected tree edit")
	}
	if _, limits, e := b.k1Tree("board", "bianbu", k1Bianbu); e != nil || len(limits) != 1 || limits[0] != "k1-bianbu-rcpu-disabled" {
		t.Fatal("missing image-specific limitation", e)
	}
	if _, _, e = b.k1Tree("board", "bianbu", k1June); e == nil {
		t.Fatal("June image requires enabled RCPU")
	}
}
