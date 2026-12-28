package serialdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// A live but quiet port blocks until the supplied context expires. EOF means
// the device went away, even if the last chunk contained an acknowledgement.
type fakePort struct {
	writes                      [][]byte
	chunks                      [][]byte
	short                       bool
	readErr, writeErr, finalErr error
	cancel                      context.CancelFunc
}

func (p *fakePort) Write(ctx context.Context, data []byte) (int, error) {
	p.writes = append(p.writes, bytes.Clone(data))
	if p.cancel != nil {
		p.cancel()
	}
	if p.short {
		return len(data) - 1, nil
	}
	return len(data), p.writeErr
}

func (p *fakePort) Read(ctx context.Context, data []byte) (int, error) {
	if len(p.chunks) > 0 {
		chunk := p.chunks[0]
		p.chunks = p.chunks[1:]
		return copy(data, chunk), p.readErr
	}
	if p.finalErr != nil {
		return 0, p.finalErr
	}
	<-ctx.Done()
	return 0, ctx.Err()
}

func TestSingleWriteAndFragmentedRead(t *testing.T) {
	for _, tc := range []struct{ file, id, result string }{
		{"board", "reset", ""},
		{"relay", "power-on", ""},
		{"meter", "read-voltage", "1.2345"},
	} {
		m := example(t, tc.file)
		m["timeout_ms"] = json.Number("200")
		x := prepared(t, parsed(t, m), tc.id, 3, 1)
		port := &fakePort{}
		for _, b := range x.Example() {
			port.chunks = append(port.chunks, []byte{b})
		}
		value, err := x.Run(context.Background(), port)
		if err != nil || value != tc.result || len(port.writes) != 1 || !bytes.Equal(port.writes[0], x.Send) {
			t.Fatalf("%s value %q error %v writes %x", tc.id, value, err, port.writes)
		}
	}
}

func TestNoRetryOrPartialSuccess(t *testing.T) {
	x := prepared(t, parsed(t, example(t, "board")), "reset", 1, 1)
	reply := x.Example()
	for name, port := range map[string]*fakePort{
		"short write":               {short: true},
		"write interrupted":         {writeErr: errors.New("USER-DATA")},
		"lost connection":           {finalErr: io.EOF},
		"zero read":                 {chunks: [][]byte{nil}},
		"partial read":              {chunks: [][]byte{reply[:3]}, finalErr: io.EOF},
		"disconnect with response":  {chunks: [][]byte{reply}, readErr: io.EOF},
		"disconnect after response": {chunks: [][]byte{reply}, finalErr: io.EOF},
		"unexpected read error":     {chunks: [][]byte{reply}, finalErr: errors.New("USER-DATA")},
		"early timeout":             {chunks: [][]byte{reply}, finalErr: context.DeadlineExceeded},
		"extra bytes":               {chunks: [][]byte{append(bytes.Clone(reply), 'X')}},
		"second frame":              {chunks: [][]byte{reply, reply}},
		"wrong slot":                {chunks: [][]byte{[]byte("OK RST 2\r\n")}},
		"oversize":                  {chunks: [][]byte{bytes.Repeat([]byte{'X'}, 257)}},
	} {
		value, err := x.Run(context.Background(), port)
		if err == nil || value != "" || len(port.writes) != 1 || strings.Contains(err.Error(), "USER-DATA") {
			t.Errorf("%s: value %q writes %d error %v", name, value, len(port.writes), err)
		}
	}
	x.Send[0] = 'X'
	port := &fakePort{}
	if _, err := x.Run(context.Background(), port); err == nil || len(port.writes) != 0 {
		t.Fatal("changed preview sent")
	}
}

func TestCancellationAndTimeout(t *testing.T) {
	m := example(t, "meter")
	m["timeout_ms"] = json.Number("200")
	x := prepared(t, parsed(t, m), "read-voltage", 0, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	port := &fakePort{}
	if _, err := x.Run(ctx, port); !errors.Is(err, context.Canceled) || len(port.writes) != 0 {
		t.Fatal("cancelled request issued")
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	port.cancel = cancel
	if _, err := x.Run(ctx, port); !errors.Is(err, context.Canceled) || len(port.writes) != 1 {
		t.Fatal("lost cancellation after write")
	}
	port = &fakePort{chunks: [][]byte{[]byte("1.2")}}
	if v, err := x.Run(context.Background(), port); !errors.Is(err, context.DeadlineExceeded) || v != "" || len(port.writes) != 1 {
		t.Fatal("frame without terminator accepted or retried")
	}
	// A shorter caller deadline is not an inter-frame idle indication.
	x.gap = time.Second
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	port = &fakePort{chunks: [][]byte{x.Example()}}
	if v, err := x.Run(ctx, port); !errors.Is(err, context.DeadlineExceeded) || v != "" {
		t.Fatal("caller timeout misreported as completed")
	}
}

func TestMeasurementFragmentEndsAndExtraData(t *testing.T) {
	for _, end := range []string{"\r", "\n", "\r\n"} {
		m := example(t, "meter")
		first(m)["expect"] = "VOLTS {value} V" + end
		x := prepared(t, parsed(t, m), "read-voltage", 0, 1)
		wire := []byte("VOLTS +1.2E-03 V" + end)
		port := &fakePort{chunks: [][]byte{wire[:6], wire[6:9], wire[9 : len(wire)-1], wire[len(wire)-1:]}}
		if value, err := x.Run(context.Background(), port); err != nil || value != "+1.2E-03" {
			t.Fatalf("bad ending %q result %q error %v", end, value, err)
		}
		port = &fakePort{chunks: [][]byte{wire, []byte("X")}}
		if v, err := x.Run(context.Background(), port); err == nil || v != "" {
			t.Fatal("ignored extra byte after measurement")
		}
	}
}
