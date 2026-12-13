package stationpath

import "testing"

func TestPhysicalWindowsRoots(t *testing.T) {
	// Check UNC parsing without accessing a share.
	for path, want := range map[string]string{
		"c:\\Data":                         "c:\\",
		"\\\\example.test\\images":         "\\\\example.test\\images",
		"\\\\example.test\\images\\folder": "\\\\example.test\\images",
		"\\\\example.test":                 "",
		"\\\\example.test\\pipe\\name":     "",
		"\\\\?\\C:\\images":                "",
		"\\\\.\\C:\\images":                "",
		"\\\\?\\UNC\\example.test\\images": "",
		"\\??\\C:\\images":                 "",
		"1:\\images":                       "",
	} {
		if got := physicalRoot(path); got != want {
			t.Errorf("root of %q = %q, want %q", path, got, want)
		}
	}
}
