package stationimage

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBootExt(t *testing.T) {
	raw := fixture(t)[6<<20 : 14<<20]
	v, err := OpenBootExt(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	list, err := v.RegularFiles("/etc")
	if err != nil || list["bianbu_version"] == 0 {
		t.Fatalf("missing boot file: %v %v", list, err)
	}
	if found, err := v.RegularFiles("/optional/missing"); err != nil || len(found) != 0 {
		t.Fatalf("missing optional directory: %v %v", found, err)
	}
	for _, limit := range []int64{0, list["bianbu_version"] - 1, 256<<20 + 1} {
		if _, err = v.Read("/etc/bianbu_version", limit); err == nil {
			t.Fatal("exceeded read limit", limit)
		}
	}
	data, err := v.Read("/etc/bianbu_version", list["bianbu_version"])
	if err != nil || strings.TrimSpace(string(data)) != "20260908194336" {
		t.Fatal(err)
	}
	bad := bytes.Clone(raw)
	// Reuse the same inode entry twice in one ext directory.
	i := bytes.Index(bad, []byte("bianbu_version"))
	if i < 8 || bad[i-2] != byte(len("bianbu_version")) {
		t.Fatal("unexpected fixture")
	}
	a := i - 8
	n := int(binary.LittleEndian.Uint16(bad[a+4:]))
	m := a + n
	if m+24 > len(bad) {
		t.Fatal("unexpected directory length")
	}
	copy(bad[m:m+24], bad[a:a+24])
	v, err = OpenBootExt(bytes.NewReader(bad), int64(len(bad)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = v.RegularFiles("/etc"); err == nil {
		t.Fatal("accepted ambiguous ext boot directory")
	}
}

// Use the Linux tooling as an independent oracle when installed. The
// portable payload tests do not require dtc or any other host utility.
func TestBootTreeWithDTC(t *testing.T) {
	dtc, err := exec.LookPath("dtc")
	get, getErr := exec.LookPath("fdtget")
	if err != nil || getErr != nil {
		t.Skip("dtc and fdtget required for independent comparison")
	}
	cmd := exec.CommandContext(t.Context(), dtc, "-I", "dts", "-O", "dtb", "-")
	cmd.Stdin = strings.NewReader(`/dts-v1/;
/memreserve/ 0x80000000 0x00800000;
/ {
	model = "Example";
	compatible = "fixture,one", "fixture,two";
	chosen { bootargs = "obsolete"; linux,uefi-addr = <42>; stdout-path = "serial0"; };
	soc {
		usb { status = "okay"; phandle = <77>; };
		mmc { };
	};
};`)
	input, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(input)
	tree, err := ParseBootTree(input)
	if err != nil || tree.Text("/", "compatible") != "fixture,one fixture,two" {
		t.Fatal(err)
	}
	children, err := tree.List("/soc", false)
	if err != nil || !slices.Equal(children, []string{"usb", "mmc"}) {
		t.Fatal(children, err)
	}
	if tree.RemoveChosen("stdout-path") == nil || tree.Disable("/") == nil || tree.Disable("/soc/nothing") == nil {
		t.Fatal("accepted an invalid edit")
	}
	for _, err = range []error{tree.RemoveChosen("bootargs"), tree.RemoveChosen("linux,uefi-addr"), tree.Disable("/soc/usb"), tree.Disable("/soc/mmc")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := tree.MarshalBinary()
	if err != nil || !bytes.Equal(original, input) || !bytes.Equal(data[40:be(data, 8)], input[40:be(input, 8)]) {
		t.Fatal("lost input or memory reservations", err)
	}
	path := filepath.Join(t.TempDir(), "checked.dtb")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][4]string{
		{"s", "/chosen", "bootargs", "omitted"}, {"u", "/chosen", "linux,uefi-addr", "omitted"},
		{"s", "/chosen", "stdout-path", "serial0"}, {"u", "/soc/usb", "phandle", "77"},
		{"s", "/soc/usb", "status", "disabled"}, {"s", "/soc/mmc", "status", "disabled"},
	} {
		got, e := exec.CommandContext(t.Context(), get, "-d", "omitted", "-t", tc[0], path, tc[1], tc[2]).Output()
		if e != nil || strings.TrimSpace(string(got)) != tc[3] {
			t.Errorf("%v: %q, %v", tc, got, e)
		}
	}
	for _, field := range []int{0, 4, 8, 12, 16, 20, 32, 36} {
		v := bytes.Clone(data)
		binary.BigEndian.PutUint32(v[field:], 0xffffffff)
		if _, e := ParseBootTree(v); e == nil {
			t.Errorf("accepted invalid field at %d", field)
		}
	}
}
