//go:build !replay_legacy

package flashplan

import (
	"context"
	"path"
)

func replayOpen(ctx context.Context, req StreamRequest) (*streamSource, error) {
	return openStream(ctx, req, req.MemoryBudget, nil)
}

func replayImages(m streamItem) (map[string]bool, error) {
	layout, err := readStreamLayout(m.layout)
	if err != nil {
		return nil, err
	}
	images := map[string]bool{}
	for _, p := range layout.partitions {
		if p.image != "" {
			images[path.Join(path.Dir(m.layoutPath), p.image)] = true
		}
	}
	return images, nil
}
