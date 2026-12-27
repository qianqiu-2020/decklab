package stationuart

import (
	"runtime"
	"slices"
	"testing"
)

func TestMacDownloadPorts(t *testing.T) {
	lookup := macDownloadPorts
	if runtime.GOOS == "darwin" {
		lookup = DownloadPorts
	}
	for p, want := range map[string][]int{"1-1": {1, 1}, "2-1.2.3": {2, 1, 2, 3}, "256-1.2.3.4.5.6.255": {256, 1, 2, 3, 4, 5, 6, 255}} {
		got, err := lookup(p)
		if err != nil || len(got) != 1 || !slices.Equal(got[0], want) {
			t.Fatalf("path %q: %v, %v", p, got, err)
		}
	}
	for _, p := range []string{"", "1", "0-1", "1-0", "1-1.02", "257-1", "1-256", "1-1.2.3.4.5.6.7.8", "1-1-1", "usb:00100000X"} {
		if got, err := lookup(p); err == nil || got != nil {
			t.Fatalf("unexpected port %q %v", p, got)
		}
	}
}
