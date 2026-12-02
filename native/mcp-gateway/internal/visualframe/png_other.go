//go:build !decklab_deflate || !linux || !cgo

package visualframe

import "image"

func platformDecode([]byte, image.Config) image.Image { return nil }
