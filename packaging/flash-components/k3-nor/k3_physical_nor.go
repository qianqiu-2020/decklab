package flashplan

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// A K3 strapped to boot from UFS can still have a separate NOR. The active
// Fastboot backend cannot establish the presence or identity of that chip.
var errK3NORUnavailable = errors.New("cannot confirm one physical K3 NOR and its layout")

type k3Root struct {
	Name               string
	Size, Erase, MinIO int64
}

var k3MinIO = regexp.MustCompile(`^min I/O: 0x([0-9a-fA-F]+) bytes$`)

func parseK3Root(text string) (k3Root, error) {
	bad := func() (k3Root, error) { return k3Root{}, errK3NORUnavailable }
	var r k3Root
	var nor bool
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		field := strings.TrimPrefix(line, "- ")
		switch {
		case strings.HasPrefix(line, "*"):
			match := mtdRootName.FindStringSubmatch(line)
			// U-Boot keeps 19 bytes plus the NUL. A truncated name or a
			// partition alias cannot uniquely identify the physical chip.
			if r.Name != "" || match == nil || len(match[1]) > 19 || norTarget(match[1]) {
				return bad()
			}
			r.Name = match[1]
		case strings.HasPrefix(field, "type:"):
			if nor || r.Name == "" || field != "type: NOR flash" {
				return bad()
			}
			nor = true
		case strings.HasPrefix(field, "block size:"):
			m := mtdEraseSize.FindStringSubmatch(field)
			if m == nil || m[0] != field || r.Erase != 0 {
				return bad()
			}
			n, err := strconv.ParseInt(m[1], 16, 64)
			if err != nil || n <= 0 || n > 64<<10 || n&(n-1) != 0 {
				return bad()
			}
			r.Erase = n
		case strings.HasPrefix(field, "min I/O:"):
			m := k3MinIO.FindStringSubmatch(field)
			if m == nil || r.MinIO != 0 {
				return bad()
			}
			n, err := strconv.ParseInt(m[1], 16, 64)
			if err != nil || n <= 0 || 512%n != 0 {
				return bad()
			}
			r.MinIO = n
		case strings.HasPrefix(field, "0x"):
			m := mtdRange.FindStringSubmatch(line)
			if m == nil || r.Name == "" {
				return bad()
			}
			if m[3] != r.Name {
				continue
			}
			start, e1 := strconv.ParseInt(m[1], 16, 64)
			end, e2 := strconv.ParseInt(m[2], 16, 64)
			if e1 != nil || e2 != nil || start != 0 || r.Size != 0 || end <= 0 {
				return bad()
			}
			r.Size = end
		}
	}
	if !nor || r.MinIO == 0 || r.Erase < r.MinIO || r.Size < 4<<20 || r.Size > 256<<20 || r.Size%r.Erase != 0 {
		return bad()
	}
	return r, nil
}

// Only the device that supplied this plan can open the named NOR. In
// particular, never issue "oem read:mtd" on K3: that path can read a block
// device instead, even after a successful MTD probe.
type k3ReadSource interface {
	openK3NOR(k3Root) norReader
}

func checkedK3Reader(device Device, layout StorageLayout) (norReader, error) {
	source, ok := device.(k3ReadSource)
	if !ok || layout.CapacitySource != stockRAMProtocol || !layout.CapacityVerified || layout.LayoutSourceDigest == "" {
		return nil, errK3NORUnavailable
	}
	native, err := stockNative(device)
	if err != nil {
		return nil, err
	}
	text, err := native.NativeCommand("mtd list")
	if err != nil {
		return nil, err
	}
	root, err := parseK3Root(text)
	if err != nil || digest(root) != layout.LayoutSourceDigest || root.Size != layout.Size {
		return nil, errK3NORUnavailable
	}
	return source.openK3NOR(root), nil
}

type k3PhysicalReader struct {
	nativeDevice
	nativeWriter
	root k3Root
}

func (d strictDevice) openK3NOR(root k3Root) norReader {
	return k3PhysicalReader{d, d, root}
}

func (r k3PhysicalReader) ReadNOR(offset uint32, count int64, sink io.Writer, progress func(int64, int64) error) error {
	if !nativeMTDName.MatchString(r.root.Name) || offset%512 != 0 || count <= 0 || count%512 != 0 || count > r.root.Size-int64(offset) {
		return errK3NORUnavailable
	}
	for done := int64(0); done < count; {
		n := min(int64(1<<20), count-done)
		// Reuse the download buffer, which the caller bounded the request
		// against. No console upload may intervene before the memory read.
		const buffer = 0x140000000
		cmd := fmt.Sprintf("mtd read %s %x %x %x", r.root.Name, buffer, int64(offset)+done, n)
		if err := r.NativeCommandQuiet(cmd); err != nil {
			return err
		}
		part, err := exactMemory(r.nativeDevice, buffer, n)
		if err != nil {
			return err
		}
		written, err := sink.Write(part)
		if err != nil {
			return err
		}
		if int64(written) != n {
			return io.ErrShortWrite
		}
		done += n
		if progress != nil {
			if err := progress(done, count); err != nil {
				return err
			}
		}
	}
	return nil
}
