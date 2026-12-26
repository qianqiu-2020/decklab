package stationimage

import "io"

// BootVolumeEntries lists a volume's root directory without mounting it or
// opening the files inside. A missing or unreadable root is not an empty one.
// The caller must limit src to the filesystem extent (not the entire disk).
func BootVolumeEntries(src io.ReaderAt, size int64) ([]string, error) {
	if size < 512 {
		return nil, errImage
	}
	d := &device{src, size, &budget{left: 16 << 20}}
	f, alternate := extFilesystem(d), fatFilesystem(d)
	if f == nil {
		f = alternate
	} else if alternate != nil {
		return nil, errImage
	}
	if f == nil {
		return nil, errImage
	}
	entries := f.list("")
	if d.budget.err != nil {
		return nil, d.budget.err
	}
	if f.bad || f.incompleteDirectory || len(entries) == 0 {
		return nil, errImage
	}
	names := make([]string, 0, len(entries))
	for _, n := range entries {
		names = append(names, n.name)
	}
	return names, nil
}
