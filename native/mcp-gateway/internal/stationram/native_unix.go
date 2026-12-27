//go:build linux || darwin

package stationram

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"

	"decklab/mcp-gateway/internal/stationimage"
)

// macOS does not ship debugfs, dtc or initramfs-tools. Use the same
// profile and selection logic against image readers instead of mounting
// partitions, loading a filesystem driver or searching the user's PATH.
type nativeImages struct {
	volumes           map[string]*stationimage.BootExt
	handles           []*os.File
	tree              *stationimage.BootTree
	disabled, removed []string
}

type partitionReader struct {
	ctx context.Context
	io.ReaderAt
}

func (r partitionReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReaderAt.ReadAt(p, off)
}

func (n *nativeImages) open(ctx context.Context, path string) (*stationimage.BootExt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if vol := n.volumes[path]; vol != nil {
		return vol, nil
	}
	if n.volumes == nil {
		n.volumes = map[string]*stationimage.BootExt{}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	n.handles = append(n.handles, f)
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	vol, err := stationimage.OpenBootExt(partitionReader{ctx, f}, st.Size())
	if err != nil {
		return nil, err
	}
	n.volumes[path] = vol
	return vol, nil
}

func (n *nativeImages) close() {
	for _, h := range n.handles {
		h.Close()
	}
}

// Check the serialized copy before it can be passed to a RAM loader.
func (n *nativeImages) writeTree(dtb string) error {
	data, err := n.tree.MarshalBinary()
	if err != nil {
		return err
	}
	check, err := stationimage.ParseBootTree(data)
	if err != nil {
		return err
	}
	for _, path := range n.disabled {
		if check.Text(path, "status") != "disabled" {
			return errors.New("could not disable storage in the RAM device tree")
		}
	}
	if len(n.removed) > 0 {
		names, err := check.List("/chosen", true)
		if err != nil {
			return err
		}
		for _, key := range n.removed {
			if slices.Contains(names, key) {
				return errors.New("unexpected boot arguments in the RAM device tree")
			}
		}
	}
	return os.WriteFile(dtb, data, 0600)
}
