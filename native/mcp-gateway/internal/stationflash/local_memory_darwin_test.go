//go:build arm64

package stationflash

import (
	"os"
	"testing"
)

func TestImportPressureOnMac(t *testing.T) {
	for _, tc := range []struct {
		level uint32
		err   error
		want  bool
	}{{1, nil, true}, {0, nil, false}, {2, nil, false}, {4, nil, false}, {3, nil, false}, {1, os.ErrPermission, false}} {
		allowed := importPressureNormal(func(key string) (uint32, error) {
			if key != "kern.memorystatus_vm_pressure_level" {
				t.Fatal("unexpected source", key)
			}
			return tc.level, tc.err
		})
		if allowed != tc.want {
			t.Errorf("level %d err %v: allowed %v", tc.level, tc.err, allowed)
		}
	}
}
