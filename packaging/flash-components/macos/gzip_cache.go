package flashplan

import (
	"compress/gzip"
	"errors"
	"io"
	"os"
)

// A preview build could accept a gzip member missing exactly its eight-byte
// trailer. Check the source once before trusting an existing preparation.
// Never rewrite the original artifact or discard its extracted files.
func verifyLegacyStream(req Request) error {
	f, err := os.Open(req.Artifact.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	var header [2]byte
	if n, err := f.ReadAt(header[:], 0); err != nil {
		if err == io.EOF && int64(n) == req.Artifact.Size {
			return nil
		}
		return err
	}
	if header != [2]byte{0x1f, 0x8b} {
		return nil
	}
	input, err := importProgress(f, req.Artifact.Size, "expanding-image", req.progress)
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(input)
	if err != nil {
		return err
	}
	defer gz.Close()
	maxBytes := min(req.MaxExpandedBytes, req.MaxCacheBytes-req.Artifact.Size) + (32 << 20)
	n, err := io.Copy(io.Discard, io.LimitReader(gz, maxBytes+1))
	if err != nil {
		return err
	}
	if n > maxBytes {
		return errors.New("prepared image exceeds expansion quota")
	}
	return nil
}
