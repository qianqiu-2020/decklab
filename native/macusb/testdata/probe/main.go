// This test-only discovery adapter exercises the public transport and the
// collector when a separately licensed executor is not an input to the test.
// It implements no storage operations and accepts only the two fixture IDs.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"

	"decklab/macusb"
)

type object = map[string]any

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--capabilities" {
		fmt.Println(`{"eeprom_identity_read":true,"k3_usb_speed":true}`)
		return
	}
	if len(os.Args) != 4 || os.Args[1] != "discover" || os.Args[2] != "--request" {
		os.Exit(2)
	}
	raw, err := os.ReadFile(os.Args[3])
	var req struct {
		Version int
		Probe   bool
		Device  object
	}
	if err != nil || json.Unmarshal(raw, &req) != nil || req.Version != 1 || req.Probe && req.Device == nil {
		os.Exit(2)
	}
	devices, err := macusb.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	rows := []object{}
	for _, dev := range devices {
		selector := object{"port_path": dev.PortPath, "usb_instance": dev.Instance, "usb_address": dev.Address,
			"usb_serial": dev.Serial, "vendor_id": dev.Vendor, "product_id": dev.Product}
		data, _ := json.Marshal(selector)
		var decoded object
		if json.Unmarshal(data, &decoded) != nil {
			os.Exit(1)
		}
		if req.Device != nil && !reflect.DeepEqual(decoded, req.Device) {
			continue
		}
		row := object{"device": selector, "usb_link_speed": dev.Speed}
		if req.Probe {
			if err := probe(dev, row); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
		rows = append(rows, row)
	}
	if err := json.NewEncoder(os.Stdout).Encode(object{"event": "result", "result": object{"devices": rows}}); err != nil {
		os.Exit(1)
	}
}

func probe(dev macusb.Device, row object) error {
	chip := map[string]string{"test-k1-001": "k1", "test-k3-001": "k3"}[dev.Serial]
	if chip == "" || dev.Vendor != 0x361c || dev.Address != 7 {
		return errors.New("fixture not attached")
	}
	b := macusb.New(1500)
	defer b.Close()
	b.SetExpectedDevice(dev.Address, dev.Vendor, dev.Product, dev.Serial)
	b.SetExpectedInstance(dev.Instance)
	if err := b.OpenByPortPath(dev.PortPath); err != nil {
		return err
	}
	if err := b.FlushBuffers(); err != nil {
		return err
	}
	identity := object{}
	for _, key := range []string{"serialno", "version-IC", "version-brom"} {
		if err := b.Write([]byte("getvar:" + key)); err != nil {
			return err
		}
		var buf [65]byte
		n, err := b.Read(buf[:])
		if err != nil || n != 65 || string(buf[:4]) != "OKAY" {
			return errors.New("bad fixture reply")
		}
		identity[key] = string(bytes.TrimRight(buf[4:], "\x00"))
	}
	if identity["serialno"] != dev.Serial {
		return errors.New("unexpected serial")
	}
	row["mode"], row["chip"], row["identity"] = "bootrom", chip, identity
	row["serial"], row["serial_source"], row["strong_serial"] = dev.Serial, "fastboot", true
	row["supported"], row["preparable"], row["can_prepare_from_image"] = true, true, true
	row["profile"] = object{"id": "auto-spacemit-gpt-v1", "chip_family": chip,
		"bootrom_identity": object{"version-IC": identity["version-IC"], "version-brom": identity["version-brom"]},
		"storages":         []object{{"id": "active", "layout_source": "spacemit-gpt", "size_getvar": "__decklab_gpt_capacity", "sector_size": 512}}}
	return nil
}
