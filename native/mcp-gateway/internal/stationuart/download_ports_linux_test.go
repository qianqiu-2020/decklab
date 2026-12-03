package stationuart

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLinuxDownloadPortsRequiresReciprocalPeer(t *testing.T) {
	for _, fixture := range []struct {
		path     string
		source   string
		peer     string
		expected [][]int
	}{
		{"4-1", "4-0:1.0/usb4-port1", "3-0:1.0/usb3-port2", [][]int{{4, 1}, {3, 2}}},
		{"5-3.5.1", "5-3.5:1.0/5-3.5-port1", "6-2.7:1.0/6-2.7-port4", [][]int{{5, 3, 5, 1}, {6, 2, 7, 4}}},
		{"4-1", "4-0:1.0/usb4-port1", "3-0:1.0/usb3-port256", [][]int{{4, 1}}},
	} {
		t.Run(fixture.peer, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, fixture.source)
			peer := filepath.Join(root, fixture.peer)
			for _, path := range []string{source, peer} {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(peer, filepath.Join(source, "peer")); err != nil {
				t.Fatal(err)
			}
			assertDownloadPorts(t, root, fixture.path, fixture.expected[:1])
			if err := os.Symlink(source, filepath.Join(peer, "peer")); err != nil {
				t.Fatal(err)
			}
			assertDownloadPorts(t, root, fixture.path, fixture.expected)
		})
	}
}

func assertDownloadPorts(t *testing.T, root, path string, expected [][]int) {
	t.Helper()
	reply, err := resolve(request{Mode: "linux-download-ports", Directory: root, USBPort: path})
	if err != nil || reply.DownloadPorts == nil || !reflect.DeepEqual(*reply.DownloadPorts, expected) {
		t.Fatalf("download ports reply = %+v, %v; want %v", reply, err, expected)
	}
}
