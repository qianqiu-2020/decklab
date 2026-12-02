// Package visualframe verifies DeckLab's archived desktop PNGs locally.
package visualframe

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"math"
	"strconv"
)

const maxPNGBytes = 64 << 20

// Each image has a four-byte network-order length prefix. The input contains
// screenshots from the desktop worker, and never filenames or URLs.
func inputFrame(in io.Reader) ([]byte, error) {
	var size uint32
	if err := binary.Read(in, binary.BigEndian, &size); err != nil {
		return nil, err
	}
	if size < 33 || size > maxPNGBytes {
		return nil, errors.New("invalid PNG frame length")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(in, data); err != nil {
		return nil, err
	}
	return data, nil
}

func decodePNG(data []byte) (image.Image, error) {
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > (3840*2160)/config.Height {
		return nil, errors.New("PNG frame exceeds the visual check dimensions")
	}
	if img := platformDecode(data, config); img != nil {
		return img, nil
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return PNGColors(img, data[24], data[25]), nil
}

func readPNG(in io.Reader) (image.Image, error) {
	data, err := inputFrame(in)
	if err != nil {
		return nil, err
	}
	return decodePNG(data)
}

// Compare two independent decodes concurrently. An unchanged capture needs
// just one validation, including its zlib stream and dimensions.
func compareInputs(in io.Reader, identical bool, fraction float64) (bool, error) {
	first, err := inputFrame(in)
	if err != nil {
		return false, err
	}
	var second []byte
	if !identical {
		second, err = inputFrame(in)
		if err != nil {
			return false, err
		}
	}
	if identical || bytes.Equal(first, second) {
		_, err = decodePNG(first)
		return false, err
	}
	type decoded struct {
		img image.Image
		err error
	}
	ready := make(chan decoded, 1)
	go func() {
		img, err := decodePNG(first)
		ready <- decoded{img, err}
	}()
	b, err := decodePNG(second)
	a := <-ready
	if a.err != nil {
		return false, a.err
	}
	if err != nil {
		return false, err
	}
	return PromptChanged(a.img, b, fraction)
}

func Run(in io.Reader, out io.Writer, args []string) error {
	if len(args) == 0 {
		return errors.New("missing visual frame check")
	}
	var result any
	switch args[0] {
	case "nonblack":
		if len(args) != 1 {
			return errors.New("unexpected nonblack arguments")
		}
		frame, err := readPNG(in)
		if err != nil {
			return err
		}
		result, err = Nonblack(frame)
		if err != nil {
			return err
		}
	case "prompt-changed":
		identical := len(args) == 3 && args[2] == "identical"
		if !identical && len(args) != 2 {
			return errors.New("invalid changed pixel arguments")
		}
		fraction, err := strconv.ParseFloat(args[1], 64)
		if err != nil || math.IsNaN(fraction) || fraction < 0 || fraction > 1 {
			return errors.New("invalid changed pixel fraction")
		}
		result, err = compareInputs(in, identical, fraction)
		if err != nil {
			return err
		}
	default:
		return errors.New("unknown visual frame check")
	}
	var extra [1]byte
	if n, err := io.ReadFull(in, extra[:]); n != 0 || err != io.EOF {
		return errors.New("unexpected trailing visual input")
	}
	return json.NewEncoder(out).Encode(result)
}
