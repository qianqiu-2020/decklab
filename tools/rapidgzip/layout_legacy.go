//go:build replay_legacy

package flashplan

import "context"

func replayOpen(ctx context.Context, req StreamRequest) (*streamSource, error) {
	return openStream(ctx, req.SourceURL, req.ArchiveSHA256, req.MemoryBudget, nativeBulkChunk, nil, false, false)
}

func replayImages(m streamItem) (map[string]bool, error) {
	layout, err := parsePackageGPTDescriptor(m.layout)
	if err != nil {
		return nil, err
	}
	entries, err := streamImages(m.layout, layout)
	images := map[string]bool{}
	for name := range entries {
		images[name] = true
	}
	return images, err
}
