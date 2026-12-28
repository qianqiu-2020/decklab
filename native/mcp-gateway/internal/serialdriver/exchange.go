package serialdriver

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/modbusrtu"
)

// Port is already open and reserved by the caller, who retains ownership.
// Reads must respect cancellation, including the final inter-frame guard.
type Port interface {
	Write(context.Context, []byte) (int, error)
	Read(context.Context, []byte) (int, error)
}

type Exchange struct {
	Send         []byte
	request      string
	expect       frame
	unit         string
	timeout, gap time.Duration
}

// The same command cannot express both power states, even when the
// templates differ. Compare the bytes for this wiring, including any CRC.
func (p *Profile) checkPowerPair(id string, request []byte, slot, unit int) error {
	var opposite string
	switch id {
	case "power-on":
		opposite = "power-off"
	case "power-off":
		opposite = "power-on"
	default:
		return nil
	}
	for _, a := range p.Actions {
		if a.ID == opposite {
			other, err := expand(a.format, a.send, slot, unit, false)
			if err != nil {
				return err
			}
			if bytes.Equal(request, other.prefix) {
				return errors.New("上电和断电的发送指令相同，请核对接线和指令。只有切换命令时，请改用自定义动作")
			}
			break
		}
	}
	return nil
}

// Prepare substitutes the byte address and slot as supplied. In particular,
// there is no implicit one-based to zero-based conversion for {slot}.
func (p *Profile) Prepare(actionID string, slot, unit int) (*Exchange, error) {
	if p == nil || p.Baud <= 0 || p.TimeoutMS < 200 || p.TimeoutMS > 10000 {
		return nil, errors.New("串口驱动尚未通过校验")
	}
	if slot < 0 || slot > 255 || unit < 0 || unit > 255 {
		return nil, errors.New("串口驱动的 slot 和 unit 必须在 0 至 255 之间")
	}
	for _, a := range p.Actions {
		if a.ID != actionID {
			continue
		}
		// A v1 hex request with an address byte first and a Modbus CRC
		// last needs a unicast address. Check at binding time, not on
		// import: the protocol file itself has no device address.
		template := strings.Trim(a.send, " ")
		if a.format == "hex" && strings.HasPrefix(template, "{unit}") && strings.HasSuffix(template, "{crc16}") &&
			(unit == 0 || unit > 247) {
			return nil, errors.New("Modbus RTU 设备地址须为 1 至 247，0 是广播地址，248 至 255 为保留地址")
		}
		send, err := expand(a.format, a.send, slot, unit, false)
		if err != nil {
			return nil, err
		}
		if err := p.checkPowerPair(a.ID, send.prefix, slot, unit); err != nil {
			return nil, err
		}
		expect, err := expand(a.format, a.expect, slot, unit, true)
		if err != nil {
			return nil, err
		}
		return &Exchange{
			Send: send.prefix, request: string(send.prefix), expect: expect, unit: a.Unit,
			timeout: time.Duration(p.TimeoutMS) * time.Millisecond, gap: modbusrtu.RelayGap(p.Baud),
		}, nil
	}
	return nil, errors.New("串口驱动未定义此动作")
}

// Run issues exactly one write. A partial write, lost response or cancellation
// never triggers a resend, even when it is unknown whether the device acted.
func (x *Exchange) Run(parent context.Context, port Port) (string, error) {
	if x == nil || x.request == "" || string(x.Send) != x.request || port == nil {
		return "", errors.New("串口请求无效或与预检不符")
	}
	ctx, cancel := context.WithTimeout(parent, x.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	n, err := port.Write(ctx, []byte(x.request))
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil || n != len(x.request) {
		return "", errors.New("串口发送未确认，请先核对设备状态")
	}
	var buf [maxFrame + 1]byte
	for used := 0; ; {
		n, err = port.Read(ctx, buf[used:])
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil || n <= 0 || n > len(buf)-used {
			return "", errors.New("串口读取失败，请检查设备连接")
		}
		used += n
		reply := buf[:used]
		f := x.expect
		common := min(used, len(f.prefix))
		if !bytes.Equal(reply[:common], f.prefix[:common]) || used > maxFrame {
			return "", errReply
		}
		if used < len(f.prefix) {
			continue
		}
		if f.suffix != nil {
			if used > len(f.prefix)+maxValue+len(f.suffix) {
				return "", errReply
			}
			if !bytes.HasSuffix(reply[len(f.prefix):], f.suffix) {
				continue
			}
		}
		value, err := x.Match(reply)
		if err != nil {
			return "", err
		}
		// A driver can split a reply at any byte. Check the next read too,
		// so a valid prefix followed by a second fragment cannot pass.
		idle, stop := context.WithTimeout(ctx, x.gap)
		defer stop()
		n, err = port.Read(idle, buf[:1])
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if n != 0 || !errors.Is(err, context.DeadlineExceeded) || idle.Err() != context.DeadlineExceeded {
			return "", errReply
		}
		return value, nil
	}
}
