// Package logscan counts literal matches in complete ASCII archive blocks.
// The caller owns file authorization, Unicode/ANSI semantics, row rendering
// and cursors. A negative count sends a block through its full text matcher.
package logscan

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
)

type Block struct {
	// Start byte, exclusive end byte, number of lines, matching lines.
	Span    [4]int64 `json:"span"`
	Low     string   `json:"lo,omitempty"`
	High    string   `json:"hi,omitempty"`
	NoStamp bool     `json:"unstamped,omitempty"`
}

func hasStamp(line []byte) bool {
	const pattern = "0000-00-00 00:00:00  "
	if len(line) < len(pattern) {
		return false
	}
	for i := range len(pattern) {
		if pattern[i] == '0' {
			if line[i] < '0' || line[i] > '9' {
				return false
			}
		} else if line[i] != pattern[i] {
			return false
		}
	}
	return true
}

func scan(r io.ReaderAt, start, end, blockSize int64, needle, since, until []byte, timeBounds bool) ([]Block, error) {
	lines := bufio.NewReaderSize(io.NewSectionReader(r, start, end-start), 64<<10)
	result := make([]Block, 0)
	block := Block{Span: [4]int64{start, start}}
	fragment := false
	for block.Span[1] < end {
		line, err := lines.ReadSlice('\n')
		block.Span[1] += int64(len(line))
		switch err {
		case bufio.ErrBufferFull:
			fragment = true
			if block.Span[1] < end {
				continue
			}
		case io.EOF:
			if block.Span[1] != end {
				return nil, io.ErrUnexpectedEOF
			}
		case nil:
		default:
			return nil, err
		}
		block.Span[2]++
		if timeBounds {
			if fragment {
				// An unexamined timestamp may be outside the block's known range.
				block.Low, block.High = "!", "~"
				block.NoStamp = true
			} else if hasStamp(line) {
				stamp := line[:19]
				if block.Low == "" || bytes.Compare(stamp, []byte(block.Low)) < 0 {
					block.Low = string(stamp)
				}
				if block.High == "" || bytes.Compare(stamp, []byte(block.High)) > 0 {
					block.High = string(stamp)
				}
			} else {
				block.NoStamp = true
			}
		}
		if fragment {
			// Arbitrarily long lines stay on the same side of a boundary.
			block.Span[3] = -1
			fragment = false
		} else if block.Span[3] >= 0 {
			inRange := true
			if len(since) > 0 || len(until) > 0 {
				inRange = hasStamp(line) && (len(since) == 0 || bytes.Compare(line[:19], since) >= 0) &&
					(len(until) == 0 || bytes.Compare(line[:19], until) <= 0)
			}
			if inRange {
				line = bytes.TrimRight(bytes.TrimSuffix(line, []byte{'\n'}), "\r")
				for i, ch := range line {
					if ch >= 0x80 || ch == 0x1b {
						block.Span[3] = -1
						break
					}
					if ch >= 'A' && ch <= 'Z' {
						line[i] = ch + ('a' - 'A')
					}
				}
				if block.Span[3] >= 0 && needle != nil && bytes.Contains(line, needle) {
					block.Span[3]++
				}
			}
		}
		if block.Span[1]-block.Span[0] >= blockSize || block.Span[1] == end {
			result = append(result, block)
			block = Block{Span: [4]int64{block.Span[1], block.Span[1]}}
		}
	}
	return result, nil
}

// Run only reads the regular file the collector opened on stdin. The arguments
// contain time bounds and trusted snapshot ranges. The folded needle travels
// in the child environment to keep it out of the process command line.
func Run(input *os.File, output io.Writer, args []string) error {
	if len(args) != 4 || (args[3] != "physical" && args[3] != "clock") {
		return errors.New("invalid archive scan arguments")
	}
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("expected an open regular archive")
	}
	word, ok := os.LookupEnv("DECKLAB_ARCHIVE_QUERY")
	if !ok {
		return errors.New("missing archive search query")
	}
	var needle []byte
	if word != "-" {
		needle, err = hex.DecodeString(word)
		if err != nil {
			return err
		}
	}
	ranges := strings.Split(args[2], ",")
	if len(ranges) > 256 {
		return errors.New("too many archive ranges")
	}
	spans := make([][2]int64, 0, len(ranges))
	var bytesPerBlock int64
	for _, span := range ranges {
		a, b, ok := strings.Cut(span, ":")
		start, err1 := strconv.ParseInt(a, 10, 64)
		end, err2 := strconv.ParseInt(b, 10, 64)
		if !ok || err1 != nil || err2 != nil || start < 0 || end <= start || end > info.Size() {
			return errors.New("invalid archive scan range")
		}
		spans = append(spans, [2]int64{start, end})
		// Bound the summary for the whole response, including requests with
		// hundreds of large boots. Dividing each length first avoids overflow.
		bytesPerBlock += (end-start-1)/4096 + 1
	}
	blockSize := max(int64(32<<10), bytesPerBlock)
	blocks := make([][]Block, 0, len(spans))
	for _, span := range spans {
		spanBlocks, err := scan(input, span[0], span[1], blockSize, needle, []byte(args[0]), []byte(args[1]), args[3] == "clock")
		if err != nil {
			return err
		}
		blocks = append(blocks, spanBlocks)
	}
	return json.NewEncoder(output).Encode(blocks)
}
