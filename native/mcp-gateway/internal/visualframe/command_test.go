package visualframe

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"testing"
)

func TestInvalidVisualInput(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	var framed bytes.Buffer
	binary.Write(&framed, binary.BigEndian, uint32(encoded.Len()))
	framed.Write(encoded.Bytes())
	oversized := append([]byte{}, framed.Bytes()...)
	binary.BigEndian.PutUint32(oversized[20:24], 100_000_000)
	binary.BigEndian.PutUint32(oversized[33:37], crc32.ChecksumIEEE(oversized[16:33]))
	cases := []struct {
		name string
		args []string
		data []byte
	}{
		{"missing operation", nil, nil},
		{"unknown operation", []string{"none"}, nil},
		{"missing size", []string{"nonblack"}, []byte{0, 0}},
		{"oversized input", []string{"nonblack"}, []byte{255, 255, 255, 255}},
		{"oversized dimensions", []string{"nonblack"}, oversized},
		{"truncated input", []string{"nonblack"}, framed.Bytes()[:framed.Len()-4]},
		{"invalid PNG", []string{"nonblack"}, append([]byte{0, 0, 0, 35}, make([]byte, 35)...)},
		{"extra frame", []string{"nonblack"}, append(bytes.Clone(framed.Bytes()), framed.Bytes()...)},
		{"missing second frame", []string{"prompt-changed", "0"}, framed.Bytes()},
		{"invalid threshold", []string{"prompt-changed", "NaN"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := Run(bytes.NewReader(tc.data), &output, tc.args); err == nil || output.Len() != 0 {
				t.Fatalf("invalid input accepted: err=%v result=%q", err, output.Bytes())
			}
		})
	}
}
