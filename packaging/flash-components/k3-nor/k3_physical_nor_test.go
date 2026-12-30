package flashplan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"goflash/internal/transport"
)

// The original suite supplies a high-level in-memory NOR reader. The tests
// below it exercise the actual mtd read / RAM transport as well.
func (d *readableNOR) openK3NOR(root k3Root) norReader {
	if root.Size != int64(len(d.data)) || root.Name != "d420c000.spi" {
		panic(fmt.Sprintf("unexpected mock NOR: %+v", root))
	}
	return d
}

type k3TestNOR struct {
	*readableNOR
	list                       func(int, string) (string, error)
	lists, reads, uploads, gpt int
	pending                    []byte
	fail, truncate             int
	getVarError                error
}

func newK3TestNOR() *k3TestNOR {
	return &k3TestNOR{readableNOR: &readableNOR{
		ramNORDevice: &ramNORDevice{norDevice: &norDevice{capacity: "NULL"}},
		data:         bytes.Repeat([]byte{0x6b}, 8<<20),
	}}
}

func (d *k3TestNOR) GetVar(k string) (string, error) {
	if k == "mtd-size" && d.getVarError != nil {
		return "", d.getVarError
	}
	if strings.HasPrefix(k, "partition-size:") {
		d.gpt++
		return "", errors.New("unexpected block probe")
	}
	return d.readableNOR.GetVar(k)
}

func (d *k3TestNOR) NativeCommand(cmd string) (string, error) {
	if d.pending != nil {
		panic("console upload before consuming data")
	}
	if cmd == "mtd list" {
		d.lists++
		s := testMTD("8M", d.wrongOffset, d.fillTail)
		if d.list != nil {
			return d.list(d.lists, s)
		}
		return s, nil
	}
	return d.ramNORDevice.NativeCommand(cmd)
}

func (d *k3TestNOR) ReadNOR(uint32, int64, io.Writer, func(int64, int64) error) error {
	panic("ambiguous OEM read used on a K3")
}

func (d *k3TestNOR) openK3NOR(root k3Root) norReader {
	return k3PhysicalReader{d, d, root}
}

func (d *k3TestNOR) NativeCommandQuiet(cmd string) error {
	if d.pending != nil {
		panic("second command before memory upload")
	}
	if !strings.HasPrefix(cmd, "mtd read ") {
		return d.ramNORDevice.NativeCommandQuiet(cmd)
	}
	d.reads++
	if d.reads == d.fail {
		return errors.New("USB interrupted")
	}
	var start, n int64
	if _, err := fmt.Sscanf(cmd, "mtd read d420c000.spi 140000000 %x %x", &start, &n); err != nil ||
		cmd != fmt.Sprintf("mtd read d420c000.spi 140000000 %x %x", start, n) || n <= 0 || n > 1<<20 || start < 0 || start+n > int64(len(d.data)) {
		return fmt.Errorf("unsafe command %s", cmd)
	}
	d.pending = d.data[start : start+n]
	return nil
}

func (d *k3TestNOR) ReadMemory(addr uint64, n int64) (*transport.PlannedStorageRead, error) {
	if d.pending == nil {
		return d.ramNORDevice.ReadMemory(addr, n)
	}
	data := d.pending
	d.pending = nil
	if addr != 0x140000000 || n != int64(len(data)) {
		return nil, errors.New("incorrect upload")
	}
	d.uploads++
	if d.uploads == d.truncate {
		data = data[:len(data)-1]
	}
	return &transport.PlannedStorageRead{Prefix: data, TotalBytes: n}, nil
}

func k3TestPlan(t *testing.T, d *k3TestNOR, verify string) Request {
	t.Helper()
	req := ramPayloadRequest(t)
	req.Artifact, req.Mode, req.Verify = norRequest(t).Artifact, "full", verify
	image, err := ImagePlan(req)
	if err != nil {
		t.Fatal(err)
	}
	req.Profile, req.Plan, req.PayloadCandidates = *image.ExecutionProfile, &image.Plan, image.PayloadCandidates
	checked, err := CheckPlan(req, d)
	if err != nil {
		t.Fatal(err)
	}
	if !checked.Plan.Ready || checked.Plan.WriteLayout || len(checked.Plan.Writes) != 6 || d.gpt != 0 || d.reads != 0 || d.lists != 2 || len(d.actions) > 0 {
		t.Fatal("expected a read-only full NOR plan")
	}
	req.Plan, req.TaskID, req.AttemptID = &checked.Plan, "test-full", "first"
	// The gateway sends an already checked plan during execution.
	req.Mode, req.Selections = "", nil
	return req
}

func TestK3UFSBootWithIndependentNOR(t *testing.T) {
	for _, verify := range []string{"none", "required"} {
		for _, strap := range []string{"NULL", "8M"} {
			t.Run(verify+"-"+strap, func(t *testing.T) {
				d := newK3TestNOR()
				d.capacity = strap
				req := k3TestPlan(t, d, verify)
				before := bytes.Clone(d.data)
				s, calls := norReadSession(req, d.readableNOR, nil)
				s.Device = d
				out, err := Execute(req, s, testEmit)
				if err != nil || out["write_result"] != "completed" || len(*calls) != 6 || d.gpt != 0 || d.reads != d.uploads {
					t.Fatal(err, *calls, d.reads, d.uploads)
				}
				snap := out["nor_before"].(*NORImage)
				raw, err := os.ReadFile(snap.Path)
				if err != nil || !bytes.Equal(raw, before) || bytes.Equal(d.data, before) {
					t.Fatal("bad backup", err)
				}
				if verify == "none" {
					if d.reads != 8 || out["nor_after"] != nil {
						t.Fatal("unexpected verification", d.reads)
					}
				} else if d.reads != 16 || out["verify_result"] != "verified" {
					t.Fatal("expected complete verification", d.reads, out["verify_result"])
				}
			})
		}
	}
}

func TestK3NORWorkspaceOnBlockBoot(t *testing.T) {
	d := newK3TestNOR()
	req := ramPayloadRequest(t)
	p, err := ramLoaderProfile(req)
	if err != nil {
		t.Fatal(err)
	}
	req.Profile, req.BootMaterials = p, nil
	req.TaskID, req.AttemptID = "snapshot", "one"
	snap, err := SnapshotNOR(req, d, testEmit)
	if err != nil {
		t.Fatal(err)
	}
	back := snap["snapshot"].(*NORImage)
	if len(back.Partitions) != 6 || d.gpt != 0 || d.reads != 8 {
		t.Fatalf("unexpected snapshot: %d partitions %d reads %d GPT", len(back.Partitions), d.reads, d.gpt)
	}
	req.Profile.Storages = []Storage{norCatalogueStorage()}
	req.Selections = []Selection{{Storage: "active", Partition: "opensbi", Artifact: req.Artifact}}
	req.Verify = "required"
	image, err := ImagePlan(req)
	if err != nil {
		t.Fatal(err)
	}
	req.Plan, req.PayloadCandidates = &image.Plan, image.PayloadCandidates
	checked, err := CheckPlan(req, d)
	if err != nil {
		t.Fatal(err)
	}
	if !checked.Plan.Ready || checked.Plan.WriteLayout || len(checked.Plan.Writes) != 1 || checked.Plan.Writes[0].Partition != "opensbi" || checked.Inspection.LayoutDigest != back.LayoutDigest {
		t.Fatal("raw NOR selection changed the checked snapshot")
	}
	req.TaskID, req.AttemptID = "selection", "two"
	req.Plan, req.Mode, req.Selections = &checked.Plan, "", nil
	req.NORBaseline = &Artifact{Path: back.Path, Size: back.Size, SHA256: back.SHA256}
	s, calls := norReadSession(req, d.readableNOR, nil)
	s.Device = d
	out, err := Execute(req, s, testEmit)
	if err != nil || out["verify_result"] != "verified" || len(*calls) != 1 || d.gpt != 0 {
		t.Fatal(err, *calls, d.gpt)
	}
}

func TestK3NORRequiresConsistentEvidence(t *testing.T) {
	p := Profile{ChipFamily: "k3", RAMLoaderProtocol: stockRAMProtocol, snapshotNOR: true}
	for _, capacity := range []string{"4M", "unavailable", "", "16M"} {
		d := newK3TestNOR()
		d.capacity = capacity
		if _, err := inspectRAMStorage(p, d); !errors.Is(err, errK3NORUnavailable) {
			t.Fatalf("accepted %q with 8M root: %v", capacity, err)
		}
	}
	d := newK3TestNOR()
	d.getVarError = errors.New("FAIL: no mtd device")
	if _, err := inspectRAMStorage(p, d); !errors.Is(err, errK3NORUnavailable) {
		t.Fatal(err)
	}
	d.getVarError = errors.New("USB timeout")
	if _, err := inspectRAMStorage(p, d); !errors.Is(err, d.getVarError) {
		t.Fatal("lost transport error", err)
	}
	for _, name := range []string{"nor-name-is-too-long", "opensbi"} {
		if _, err := parseK3Root(strings.ReplaceAll(testMTD("8M", false, false), "d420c000.spi", name)); err == nil {
			t.Fatal("accepted ambiguous NOR root", name)
		}
	}
}

func TestK3RejectsUnconfirmedNOR(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"second-root", "* d420c000.spi", "* other.spi\n* d420c000.spi"},
		{"bad-root", "* d420c000.spi", "* invalid name"},
		{"missing-root", "* d420c000.spi", ""},
		{"moved-root", "d420c000.spi", "other.spi"},
		{"nand", "NOR flash", "NAND flash"},
		{"erasesize", "0x10000 bytes", "0x1000 bytes"},
		{"capacity", "0x000000800000", "0x000001000000"},
		{"offset", "0x000000000000-", "0x000000000001-"},
		{"min-io", "min I/O: 0x1", "min I/O: 0x400"},
		{"no-min-io", "min I/O:", "unknown:"},
		{"missing-partition", `"opensbi"`, `"other"`},
		{"extra-partition", `"opensbi"`, "\"opensbi\"\r\n    - 0x000000000000-0x000000010000 : \"other\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newK3TestNOR()
			d.list = func(i int, s string) (string, error) {
				if i == 2 {
					return strings.ReplaceAll(s, tc.from, tc.to), nil
				}
				return s, nil
			}
			if _, _, err := nativeNORMap(d, true); err == nil || d.reads != 0 || len(d.actions) > 0 {
				t.Fatalf("accepted altered MTD list: %v", err)
			}
		})
	}
}

func TestK3ReadProblemOrReplacementStopsBeforeErase(t *testing.T) {
	for _, test := range []string{"missing", "transport-error", "changed-after-plan", "changed-before-backup", "changed-before-erase", "disconnect", "short-read"} {
		t.Run(test, func(t *testing.T) {
			d := newK3TestNOR()
			req := k3TestPlan(t, d, "none")
			transportErr := errors.New("transport timed out")
			d.list = func(i int, s string) (string, error) {
				switch test {
				case "missing":
					return "No MTD device found\r\n", errors.New("FAIL: unavailable")
				case "transport-error":
					return "", transportErr
				case "changed-after-plan", "changed-before-backup", "changed-before-erase":
					after := map[string]int{"changed-after-plan": 2, "changed-before-backup": 4, "changed-before-erase": 5}[test]
					if i > after {
						return strings.ReplaceAll(s, "d420c000.spi", "other.spi"), nil
					}
				}
				return s, nil
			}
			if test == "disconnect" {
				d.fail = 2
			}
			if test == "short-read" {
				d.truncate = 2
			}
			s, calls := norReadSession(req, d.readableNOR, nil)
			s.Device = d
			_, err := Execute(req, s, testEmit)
			if err == nil || len(*calls) != 0 || d.gpt != 0 {
				t.Fatal(err, *calls)
			}
			switch test {
			case "missing":
				if ErrorCode(err) != "nor-storage-unavailable" {
					t.Fatal(err, ErrorCode(err))
				}
			case "transport-error":
				if !errors.Is(err, transportErr) || ErrorCode(err) == "nor-storage-unavailable" {
					t.Fatal(err)
				}
			case "short-read", "disconnect":
				if d.reads != 2 {
					t.Fatal("failed read retried", d.reads)
				}
			case "changed-before-erase":
				if d.reads != 8 {
					t.Fatal("expected completed backup before swap", d.reads)
				}
			}
		})
	}
}
