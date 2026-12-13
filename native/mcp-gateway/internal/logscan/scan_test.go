package logscan

import (
	"bytes"
	"io"
	"reflect"
	"testing"
)

func TestBlocksKeepOffsetsAndCount(t *testing.T) {
	data := []byte("offset\n2026-10-03 12:00:00  AaaAA\r\r\n2026-10-03 12:00:01  match\n2025-10-03 12:00:00  AAA\n\nAAA")
	block, err := scan(bytes.NewReader(data), 7, int64(len(data)), 24, []byte("aaa"), []byte("2026"), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if expected := []Block{{Span: [4]int64{7, 36, 1, 1}}, {Span: [4]int64{36, 63, 1, 0}}, {Span: [4]int64{63, 88, 1, 0}}, {Span: [4]int64{88, 92, 2, 0}}}; !reflect.DeepEqual(block, expected) {
		t.Fatalf("%v", block)
	}
}

func TestCasefoldEscapeAndOverlongLinesGoToTextMatcher(t *testing.T) {
	for _, data := range [][]byte{[]byte("Kernel\n"), []byte("ke\033[1mrnel\n"), bytes.Repeat([]byte("A"), 128<<10)} {
		blocks, err := scan(bytes.NewReader(data), 0, int64(len(data)), 1024, []byte("kernel"), nil, nil, false)
		if err != nil || len(blocks) != 1 || blocks[0].Span != ([4]int64{0, int64(len(data)), 1, -1}) {
			t.Fatalf("length %d, blocks %v, error %v", len(data), blocks, err)
		}
	}
}

func TestShortenedSnapshotFails(t *testing.T) {
	if _, err := scan(bytes.NewReader([]byte("a\n")), 0, 3, 128, nil, nil, nil, false); err != io.ErrUnexpectedEOF {
		t.Fatal(err)
	}
}

func TestBootCandidateIndexRetainsCoordinatesAndTrailingFragment(t *testing.T) {
	start := []byte("ignored\n")
	a := []byte("2026-10-03 12:00:10  raw output\n")
	b := []byte("2026-10-03 11:00:00  [ 0.0] LINUX version 6\n")
	fragment := []byte("2026-10-03 14:00:00  restarting")
	data := []byte(string(start) + string(a) + string(b) + string(fragment))
	res, err := bootRanges(bytes.NewReader(data), int64(len(start)), int64(len(data)), "2026-10-03 12:30:00")
	if err != nil || res.Ordered || res.Lines != 2 || res.Last != "2026-10-03 11:00:00" ||
		res.High != "2026-10-03 12:00:10" || res.Low != res.Last || int(res.End) != len(data)-len(fragment) ||
		len(res.Candidates) != 1 || res.Candidates[0] != ([2]int64{int64(len(start) + len(a)), 1}) {
		t.Fatal(res, err)
	}
}

func TestBootCandidatesIncludeFirmwareAndKernelHandoffs(t *testing.T) {
	data := []byte("ROM: usb download handler\nfastboot_handle_command: continue\nStarting kernel ...\n" +
		"EFI stub: Booting Linux Kernel\n<6>[    0.000000] Booting Linux on CPU 0\n")
	res, err := bootRanges(bytes.NewReader(data), 0, int64(len(data)), "")
	if err != nil || len(res.Candidates) != 5 {
		t.Fatal(res, err)
	}
}
