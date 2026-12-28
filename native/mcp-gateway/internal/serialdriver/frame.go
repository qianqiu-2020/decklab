package serialdriver

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/modbusrtu"
)

const (
	maxFrame = 256
	maxValue = 48
)

// A fixed frame consists entirely of prefix. A numerical frame always has
// a nonempty suffix so the end of the reading never depends on a timeout.
type frame struct {
	prefix, suffix []byte
}

var decimal = regexp.MustCompile("^[+-]?([0-9]+([.][0-9]*)?|[.][0-9]+)([eE][+-]?[0-9]+)?$")

// ValidReading checks a receipt without rounding the original instrument text.
func ValidReading(value, unit string) bool {
	if len(value) > maxValue || !decimal.MatchString(value) || !printable(unit, 16) {
		return false
	}
	v, err := strconv.ParseFloat(value, 64)
	return err == nil && !math.IsInf(v, 0) && !math.IsNaN(v)
}

func expand(format, template string, slot, unit int, reply bool) (frame, error) {
	if len(template) == 0 || len(template) > 2048 {
		return frame{}, errors.New("模板长度应为 1 至 2048 字节")
	}
	isHex := format == "hex"
	var data []byte
	valueAt := -1
	for len(template) > 0 {
		switch {
		case template[0] == '{':
			key, rest, closed := strings.Cut(template[1:], "}")
			if !closed {
				return frame{}, errors.New("占位符缺少右花括号")
			}
			template = rest
			switch key {
			case "slot", "unit":
				n := slot
				if key == "unit" {
					n = unit
				}
				if isHex {
					data = append(data, byte(n))
				} else {
					data = strconv.AppendInt(data, int64(n), 10)
				}
			case "crc16":
				if !isHex || len(data) == 0 || strings.Trim(template, " ") != "" {
					return frame{}, errors.New("{crc16} 只能放在非空 hex 帧的末尾")
				}
				data = binary.LittleEndian.AppendUint16(data, modbusrtu.CRC16(data))
			case "value":
				if !reply || isHex || valueAt >= 0 {
					return frame{}, errors.New("{value} 只能在 text 响应中出现一次")
				}
				valueAt = len(data)
			default:
				return frame{}, errors.New("包含未知占位符")
			}
		case isHex && template[0] == ' ':
			template = template[1:]
		case isHex:
			var b [1]byte
			if len(template) < 2 {
				return frame{}, errors.New("hex 缺少完整字节")
			}
			if _, err := hex.Decode(b[:], []byte(template[:2])); err != nil {
				return frame{}, errors.New("hex 应使用成对的十六进制数字，字节间可加空格")
			}
			data = append(data, b[0])
			template = template[2:]
		default:
			c := template[0]
			if c == '}' || ((c < ' ' || c > '~') && c != '\r' && c != '\n' && c != '\t') {
				return frame{}, errors.New("text 仅支持可见 ASCII、回车、换行、制表和成对的占位符")
			}
			data = append(data, c)
			template = template[1:]
		}
	}
	if len(data) == 0 || len(data) > maxFrame || valueAt >= 0 && len(data)+maxValue > maxFrame {
		return frame{}, errors.New("帧须为 1 至 256 字节，读数预留 48 字节")
	}
	if valueAt < 0 {
		return frame{prefix: data}, nil
	}
	if valueAt == len(data) || (data[len(data)-1] != '\n' && data[len(data)-1] != '\r') {
		return frame{}, errors.New("读数响应须以回车或换行结束")
	}
	return frame{prefix: data[:valueAt], suffix: data[valueAt:]}, nil
}

// Example returns an independent simulated reply, never a device reading.
func (x *Exchange) Example() []byte {
	reply := bytes.Clone(x.expect.prefix)
	if x.expect.suffix != nil {
		reply = append(reply, "1.2345"...)
		reply = append(reply, x.expect.suffix...)
	}
	return reply
}

var errReply = errors.New("串口回复与驱动声明的完整响应不符")

// Match validates one complete response. It never searches a stream for an
// acknowledgement, drops trailing bytes, or returns raw replies on failure.
func (x *Exchange) Match(reply []byte) (string, error) {
	if x == nil || len(reply) == 0 || len(reply) > maxFrame {
		return "", errReply
	}
	f := x.expect
	if f.suffix == nil {
		if !bytes.Equal(reply, f.prefix) {
			return "", errReply
		}
		return "", nil
	}
	if len(reply) <= len(f.prefix)+len(f.suffix) ||
		!bytes.HasPrefix(reply, f.prefix) || !bytes.HasSuffix(reply, f.suffix) {
		return "", errReply
	}
	value := string(reply[len(f.prefix) : len(reply)-len(f.suffix)])
	if !ValidReading(value, x.unit) {
		return "", errReply
	}
	return value, nil
}
