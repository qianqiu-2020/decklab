//go:build linux || darwin

package stationuart

import (
	"bytes"
	"strconv"
	"strings"
)

func macReaderPaths(ports []Port) map[string]Port {
	paths := make(map[string]Port)
	for _, p := range ports {
		if suffix, ok := strings.CutPrefix(p.Device, "/dev/cu."); ok {
			paths[p.Device] = p
			paths["/dev/tty."+suffix] = p
		} else if macPTY.MatchString(p.Device) {
			paths[p.Device] = p
		}
	}
	return paths
}

// -F0 uses NUL-delimited fields and a newline between process/file records.
func macReaders(data []byte, paths map[string]Port, self int) map[Port]*Conflict {
	found := make(map[Port]*Conflict)
	var pid int
	var name string
	var readable bool
	for field := range bytes.SplitSeq(data, []byte{0}) {
		field = bytes.TrimPrefix(field, []byte{'\n'})
		if len(field) < 2 {
			continue
		}
		value := string(field[1:])
		switch field[0] {
		case 'p':
			pid, _ = strconv.Atoi(value)
			name, readable = "", false
		case 'c':
			if !strings.ContainsAny(value, "\r\n") {
				name = value
			}
		case 'f':
			readable = false
		case 'a':
			readable = value == "r" || value == "u"
		case 'n':
			if p, ok := paths[value]; ok && pid > 0 && pid != self && readable && found[p] == nil {
				found[p] = &Conflict{Kind: "reader", PID: pid, Process: name}
			}
		}
	}
	return found
}
