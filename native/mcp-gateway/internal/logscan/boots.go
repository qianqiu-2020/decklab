package logscan

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
)

type bootIndex struct {
	End        int64      `json:"end"`
	Lines      int64      `json:"lines"`
	Low        string     `json:"low"`
	High       string     `json:"high"`
	Last       string     `json:"last"`
	Ordered    bool       `json:"ordered"`
	Candidates [][2]int64 `json:"candidates"`
}

func bootRanges(input io.ReaderAt, start, end int64, previous string) (bootIndex, error) {
	out := bootIndex{End: start, Ordered: true, Last: previous}
	r := bufio.NewReaderSize(io.NewSectionReader(input, start, end-start), 64<<10)
	for out.End < end {
		line, err := r.ReadSlice('\n')
		if err == io.EOF && out.End+int64(len(line)) == end {
			// The collector may still be writing this line. The next pass
			// resumes at the previous complete newline just like the reader.
			break
		}
		if err != nil {
			return out, err
		}
		payload := line
		if hasStamp(line) {
			stamp := line[:19]
			if bytes.Compare(stamp, []byte(out.Last)) < 0 {
				out.Ordered = false
			}
			if !bytes.Equal(stamp, []byte(out.Last)) {
				out.Last = string(stamp)
			}
			if out.Low == "" || out.Last < out.Low {
				out.Low = out.Last
			}
			if out.Last > out.High {
				out.High = out.Last
			}
			payload = line[21:]
		}
		// Leave marker classification, ANSI and cross-file boot grouping to
		// the original implementation. Only plausible lines are reread.
		for i, c := range payload {
			if c >= 'A' && c <= 'Z' {
				payload[i] += 'a' - 'A'
			}
		}
		if bytes.Contains(payload, []byte("sys:")) || bytes.Contains(payload, []byte("u-boot")) ||
			bytes.Contains(payload, []byte("linux version ")) || bytes.Contains(payload, []byte("booting linux")) ||
			bytes.Contains(payload, []byte("starting kernel")) ||
			bytes.Contains(payload, []byte("rom: usb download handler")) || bytes.Contains(payload, []byte("fastboot_handle_command: continue")) ||
			bytes.IndexByte(payload, 0x1b) >= 0 {
			out.Candidates = append(out.Candidates, [2]int64{out.End, out.Lines})
			if len(out.Candidates) > 8192 {
				return out, errors.New("dense candidate set requires the complete marker reader")
			}
		}
		out.End += int64(len(line))
		out.Lines++
	}
	return out, nil
}

func Boots(input *os.File, output io.Writer, args []string) error {
	if len(args) != 3 {
		return errors.New("invalid boot index arguments")
	}
	start, a := strconv.ParseInt(args[0], 10, 64)
	end, b := strconv.ParseInt(args[1], 10, 64)
	st, err := input.Stat()
	if a != nil || b != nil || err != nil || !st.Mode().IsRegular() || start < 0 || end < start || end > st.Size() {
		return errors.New("invalid archive boot snapshot")
	}
	index, err := bootRanges(input, start, end, args[2])
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(index)
}
