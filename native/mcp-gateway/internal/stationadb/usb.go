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
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, err
	}
	// Some Windows ADB hosts identify a USB transport without publishing a
	// bus path. Ask the server for the connection type, never infer USB from
	// the ADB serial, which can be cloned and can also identify a TCP device.
	if err := smartRequest(conn, "host:track-devices-proto-text"); err != nil {
		_ = conn.Close()
		return singleUSB(dial)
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
	return usbIDs(string(layout)), nil
}

func usbIDs(text string) []string {
	result := []string{}
	for _, block := range strings.Split(text, "device {\n")[1:] {
		body, _, closed := strings.Cut(block, "\n}")
		if !closed {
			continue
		}
		var state, kind, id string
		for _, line := range strings.Split(body, "\n") {
			field, value, _ := strings.Cut(line, ": ")
			switch field {
			case "  state":
				state = value
			case "  connection_type":
				kind = value
			case "  transport_id":
				id = value
			}
		}
		if state == "DEVICE" && kind == "USB" && validTransportID(id) {
			result = append(result, id)
		}
	}
	return result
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
