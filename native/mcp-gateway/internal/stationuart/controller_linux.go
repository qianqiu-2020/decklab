package stationuart

import (
	"os"
	"path/filepath"
	"strings"
)

func ControllerCandidate(device string) (string, bool) {
	return candidateAt("/sys/class/tty", device)
}

func candidateAt(class, device string) (string, bool) {
	dir, e := filepath.EvalSymlinks(filepath.Join(class, filepath.Base(device), "device"))
	if e != nil {
		return "", false
	}
	for ; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		vid, e := os.ReadFile(filepath.Join(dir, "idVendor"))
		if os.IsNotExist(e) {
			continue
		}
		pid, err := os.ReadFile(filepath.Join(dir, "idProduct"))
		if e != nil || err != nil || !strings.EqualFold(strings.TrimSpace(string(vid)), "303a") || strings.TrimSpace(string(pid)) != "1001" {
			return "", false
		}
		id, e := os.ReadFile(filepath.Join(dir, "serial"))
		return strings.TrimSpace(string(id)), e == nil || os.IsNotExist(e)
	}
	return "", false
}
