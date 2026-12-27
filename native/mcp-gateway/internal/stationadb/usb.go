package stationadb

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

func listUSB(dial func() (net.Conn, error)) ([]string, error) {
	conn, err := dial()
	if err != nil {
		return nil, err
	}
	rows, err := trackDevices(conn)
	if errors.Is(err, errTrackUnsupported) {
		return singleUSB(dial)
	}
	if err != nil {
		return nil, err
	}
	result := []string{}
	for _, row := range rows {
		if row.state == "DEVICE" && row.kind == "USB" && validTransportID(row.id) {
			result = append(result, row.id)
		}
	}
	return result, nil
}

var errTrackUnsupported = errors.New("ADB 暂不支持读取设备传输类型")

type transportEntry struct {
	state, kind, id, address string
}

func trackDevices(conn net.Conn) ([]transportEntry, error) {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, err
	}
	// Some Windows ADB hosts identify a USB transport without publishing a
	// bus path. Ask the server for the connection type, never infer USB from
	// the ADB serial, which can be cloned and can also identify a TCP device.
	if err := smartRequest(conn, "host:track-devices-proto-text"); err != nil {
		return nil, errTrackUnsupported
	}
	var length [4]byte
	if _, err := io.ReadFull(conn, length[:]); err != nil {
		return nil, err
	}
	size, err := strconv.ParseUint(string(length[:]), 16, 16)
	if err != nil {
		return nil, errors.New("ADB 返回了无效的 USB 设备列表长度")
	}
	layout := make([]byte, size)
	if _, err := io.ReadFull(conn, layout); err != nil {
		return nil, err
	}
	return transportEntries(string(layout))
}

// Keep only the fields needed for a physical association. In particular,
// descriptor serials and model strings are neither trusted nor logged.
func transportEntries(text string) ([]transportEntry, error) {
	var rows []transportEntry
	seen := map[string]bool{}
	for len(text) != 0 {
		body, rest, closed := strings.Cut(text, "\n}")
		body, ok := strings.CutPrefix(body, "device {\n")
		if !closed || !ok {
			return nil, ErrListing
		}
		text = strings.TrimPrefix(rest, "\n")
		row := transportEntry{}
		for line := range strings.SplitSeq(body, "\n") {
			field, value, _ := strings.Cut(line, ": ")
			var target *string
			switch field {
			case "  state":
				target = &row.state
			case "  connection_type":
				target = &row.kind
			case "  transport_id":
				target = &row.id
			case "  bus_address":
				var err error
				value, err = strconv.Unquote(value)
				if err != nil {
					return nil, ErrListing
				}
				target = &row.address
			default:
				continue
			}
			if *target != "" || value == "" {
				return nil, ErrListing
			}
			*target = value
		}
		if !validTransportID(row.id) || seen[row.id] {
			return nil, ErrListing
		}
		seen[row.id] = true
		rows = append(rows, row)
	}
	return rows, nil
}

func singleUSB(dial func() (net.Conn, error)) ([]string, error) {
	conn, err := dial()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, err
	}
	// A legacy server accepts this only when it can select one USB device.
	if err := smartRequest(conn, "host:tport:usb"); err != nil {
		return nil, err
	}
	var id uint64
	if err := binary.Read(conn, binary.LittleEndian, &id); err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, errors.New("ADB 返回了无效的 USB 端点编号")
	}
	return []string{strconv.FormatUint(id, 10)}, nil
}
