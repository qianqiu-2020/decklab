package stationflash

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

func usbNotice(packet []byte, ports []string) Document {
	fields := map[string]string{}
	for _, part := range strings.Split(string(packet), "\x00") {
		if k, v, ok := strings.Cut(part, "="); ok {
			fields[k] = v
		}
	}
	action := fields["ACTION"]
	port := path.Base(fields["DEVPATH"])
	if fields["SUBSYSTEM"] != "usb" || fields["DEVTYPE"] != "usb_device" || action != "add" && action != "remove" || !slices.Contains(ports, port) {
		return nil
	}
	d := Document{"event": "host-usb", "status": action, "usb_port": port}
	vendor, rest, _ := strings.Cut(fields["PRODUCT"], "/")
	product, _, _ := strings.Cut(rest, "/")
	put := func(key, s string, base, bits int) {
		if value, e := strconv.ParseUint(s, base, bits); e == nil && value > 0 {
			d[key] = int64(value)
		}
	}
	put("vendor_id", vendor, 16, 16)
	put("product_id", product, 16, 16)
	put("usb_address", fields["DEVNUM"], 10, 7)
	return d
}

// Listen only for kernel notices. Do not enumerate targets, claim a device
// or start another executor for evidence collection.
func observeUSB(_ context.Context, port, _ string, start Document) usbMonitor {
	ports := []string{port}
	paths, _ := stationuart.DownloadPorts(port)
	for _, p := range paths {
		if other := evidencePort(p); other != "" && !slices.Contains(ports, other) {
			ports = append(ports, other)
		}
	}
	slices.Sort(ports)
	start["watched_usb_ports"], start["usb_observation"] = ports, "unavailable-on-host"
	fd, e := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, unix.NETLINK_KOBJECT_UEVENT)
	if e != nil {
		return usbMonitor{}
	}
	if unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1}) != nil {
		unix.Close(fd)
		return usbMonitor{}
	}
	start["usb_observation"] = "watching"
	buf := make([]byte, 16384)
	stopped := false
	return usbMonitor{close: func() { unix.Close(fd) }, drain: func(record EventSink) error {
		for i := 0; i < 64 && !stopped; i++ {
			n, peer, e := unix.Recvfrom(fd, buf, unix.MSG_TRUNC)
			if e == unix.EAGAIN {
				return nil
			}
			if e != nil {
				stopped = true
				return record(Document{"event": "host-usb", "status": "observation-interrupted"})
			}
			if from, ok := peer.(*unix.SockaddrNetlink); ok && from.Pid == 0 && n > 0 && n <= len(buf) {
				if d := usbNotice(buf[:n], ports); d != nil {
					if e := record(d); e != nil {
						return e
					}
				}
			}
		}
		return nil
	}}
}
