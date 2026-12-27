package stationuart

import "context"

func WriteGuarded(ctx context.Context, path string, identity [3]uint64, data []byte, guards WriteGuards) (int, error) {
	return (&Capture{writer: -1}).write(ctx, CaptureRequest{Path: path, Identity: identity}, data, guards)
}
