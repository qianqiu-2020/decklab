package serialdriver

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/modbusrtu"
)

func example(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "examples", "serial-drivers", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&m); err != nil || !json.Valid(data) {
		t.Fatalf("invalid %s.json: %v", name, err)
	}
	return m
}

func first(m map[string]any) map[string]any {
	return m["actions"].([]any)[0].(map[string]any)
}

func parsed(t *testing.T, m map[string]any) *Profile {
	t.Helper()
	p, err := Parse(m)
	if err != nil || Validate(m) != nil {
		t.Fatal(err)
	}
	return p
}

func prepared(t *testing.T, p *Profile, id string, slot, unit int) *Exchange {
	t.Helper()
	x, err := p.Prepare(id, slot, unit)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestExamples(t *testing.T) {
	for _, name := range []string{"board", "meter", "relay"} {
		p := parsed(t, example(t, name))
		for _, a := range p.Actions {
			x := prepared(t, p, a.ID, 0, 1)
			preview := x.Example()
			value, err := x.Match(preview)
			if err != nil || (value != "") != (a.Unit != "") {
				t.Fatalf("preview %s: %q %v", a.ID, value, err)
			}
			preview[len(preview)-1] ^= 1
			if _, err := x.Match(preview); err == nil || bytes.Equal(x.Example(), preview) {
				t.Fatalf("mutable example accepted for %s", a.ID)
			}
		}
	}
	p := parsed(t, example(t, "board"))
	if p.Baud != 115200 || p.TimeoutMS != 1500 || p.ID != "ascii-board" || p.Actions[2].Label != "复位" {
		t.Fatal("missing profile metadata")
	}
	reset := prepared(t, p, "reset", 255, 0)
	if string(reset.Send) != "RST 255\r\n" || string(reset.Example()) != "OK RST 255\r\n" {
		t.Fatal("incorrect slot or CRLF")
	}
	for _, invalid := range []string{"OK RST 25\r\n", "OK RST 255\n", "OK RST 255\r\n ", "OLD\nOK RST 255\r\n"} {
		if _, err := reset.Match([]byte(invalid)); err == nil {
			t.Fatal("accepted partial or unsolicited response")
		}
	}
	for _, n := range []int{-1, 256} {
		if _, err := p.Prepare("reset", n, 1); err == nil {
			t.Fatal("bad slot")
		}
		if _, err := p.Prepare("reset", 0, n); err == nil {
			t.Fatal("bad address")
		}
	}
	if _, err := p.Prepare("missing", 0, 1); err == nil {
		t.Fatal("unknown action")
	}
}

func TestRelayUsesRawOffsetAndLittleEndianCRC(t *testing.T) {
	p := parsed(t, example(t, "relay"))
	if modbusrtu.CRC16([]byte("123456789")) != 0x4b37 {
		t.Fatal("Modbus CRC check vector")
	}
	for _, tc := range []struct {
		id, wire string
		on       bool
	}{
		{"power-on", "01050000ff008c3a", true},
		{"power-off", "010500000000cdca", false},
	} {
		x := prepared(t, p, tc.id, 0, 1)
		if hex.EncodeToString(x.Send) != tc.wire || !bytes.Equal(x.Send, x.Example()) {
			t.Fatalf("%s %x", tc.id, x.Send)
		}
		bad := x.Example()
		bad[7] ^= 1
		if _, err := x.Match(bad); err == nil {
			t.Fatal("bad CRC")
		}
		for _, unit := range []int{1, 42, 247} {
			for _, slot := range []int{0, 1, 15, 255} {
				legacy := modbusrtu.WriteCoil(unit, slot+1, tc.on)
				if !bytes.Equal(prepared(t, p, tc.id, slot, unit).Send, legacy[:]) {
					t.Fatal("existing relay frame changed")
				}
			}
		}
	}
}

func TestRTURequestsRequireUnicastAddress(t *testing.T) {
	relay := parsed(t, example(t, "relay"))
	custom := example(t, "relay")
	custom["name"], custom["id"] = "控制器", "my-device"
	a := first(custom)
	a["id"], a["send"], a["expect"] = "set-channel", "  {unit}0600{slot}0001{crc16}  ", "A5"
	for _, p := range []*Profile{relay, parsed(t, custom)} {
		for _, action := range p.Actions {
			for unit := 0; unit <= 255; unit++ {
				x, err := p.Prepare(action.ID, 0, unit)
				if unit == 0 || unit > 247 {
					if x != nil || err == nil || !strings.Contains(err.Error(), "1 至 247") {
						t.Fatalf("%s allowed broadcast or reserved address %d: %v", action.ID, unit, err)
					}
				} else if err != nil || x.Send[0] != byte(unit) {
					t.Fatalf("%s changed valid address %d: %v", action.ID, unit, err)
				}
			}
		}
	}
}

func TestCustomFramesRetainFullByteAddress(t *testing.T) {
	// Neither a driver ID, nor a checksum alone, nor the reply layout
	// identifies a Modbus request. Keep custom byte protocols usable.
	for _, tc := range []struct{ format, send, expect string }{
		{"hex", "AA {unit} {slot} {crc16}", "{unit} 05 {crc16}"},
		{"hex", "{unit} 05 {slot}", "{unit} 05 {crc16}"},
		{"hex", "{slot} {unit} {crc16}", "AA"},
		{"text", "{unit} {slot}\r", "OK\n"},
	} {
		m := example(t, "relay")
		a := first(m)
		a["format"], a["send"], a["expect"] = tc.format, tc.send, tc.expect
		p := parsed(t, m)
		for _, unit := range []int{0, 248, 255} {
			x := prepared(t, p, "power-on", 255, unit)
			if _, err := x.Match(x.Example()); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Prepare("power-off", 255, unit); err == nil {
				t.Fatal("a custom frame disabled validation of a sibling RTU action")
			}
		}
	}
}

func TestPowerActionsCompareBoundCommands(t *testing.T) {
	relay := example(t, "relay")
	off := relay["actions"].([]any)[1].(map[string]any)
	// Different spacing and letter case, same bytes including the CRC.
	// Leaving the off acknowledgement untouched does not make this safe.
	off["send"] = "{unit}0500{slot}ff00{crc16}"
	board := example(t, "board")
	first(board)["send"] = "P {slot} {unit}\r"
	boardOff := board["actions"].([]any)[1].(map[string]any)
	boardOff["send"] = "P 0 1\r"
	mixed := example(t, "board")
	mixedOff := mixed["actions"].([]any)[1].(map[string]any)
	mixedOff["format"], mixedOff["send"], mixedOff["expect"] = "hex", "4F 4E 20 30 0D 0A", "FF"
	for _, profile := range []map[string]any{relay, board, mixed} {
		p := parsed(t, profile)
		for _, id := range []string{"power-off", "power-on"} {
			x, err := p.Prepare(id, 0, 1)
			if x != nil || err == nil || !strings.Contains(err.Error(), "上电和断电") {
				t.Fatalf("unsafe %s command: %v", id, err)
			}
		}
	}
	for _, id := range []string{"power-on", "power-off"} {
		prepared(t, parsed(t, board), id, 1, 1)
		prepared(t, parsed(t, board), id, 0, 2)
		prepared(t, parsed(t, mixed), id, 1, 1)
	}
	boardOff["id"] = "custom-action"
	p := parsed(t, board)
	for _, id := range []string{"power-on", "custom-action", "reset"} {
		prepared(t, p, id, 0, 1)
	}
}

func TestMeasurementBoundaries(t *testing.T) {
	for _, end := range []string{"\r", "\n", "\r\n"} {
		m := example(t, "meter")
		a := first(m)
		a["send"] = "READ {unit},{slot}" + end
		a["expect"] = "U={value} V" + end
		x := prepared(t, parsed(t, m), "read-voltage", 0, 255)
		if string(x.Send) != "READ 255,0"+end {
			t.Fatal("address must be decimal in text")
		}
		for _, value := range []string{"0", "-0.00", ".12", "42.", "+1.02340E-03", strings.Repeat("2", 48)} {
			got, err := x.Match([]byte("U=" + value + " V" + end))
			if err != nil || got != value || !ValidReading(got, "V") {
				t.Fatalf("lost measurement %q: %q %v", value, got, err)
			}
		}
		for _, value := range []string{"", "NaN", "-Inf", "1e309", "0x2", "1_2", " 1", "1 ", "2\n3", "１２",
			"1,25", "-", ".e3", "1e", strings.Repeat("1", 49)} {
			if got, err := x.Match([]byte("U=" + value + " V" + end)); got != "" || err == nil || ValidReading(value, "V") {
				t.Fatalf("accepted invalid reading %q", value)
			}
		}
	}
	for _, unit := range []string{"", "\n", " V", "mA ", strings.Repeat("Ω", 17)} {
		if ValidReading("1", unit) {
			t.Fatal("bad unit")
		}
	}
}

func TestInvalidProfilesAndTemplates(t *testing.T) {
	for _, id := range []string{"reset", "power-on", "power-off", "enter-download", "wake"} {
		if ValidCustomActionID(id) || !ValidActionID(id) {
			t.Fatalf("wrong standard route %s", id)
		}
	}
	if !ValidCustomActionID("read-voltage") {
		t.Fatal("custom route unavailable")
	}
	reject := func(m map[string]any) {
		t.Helper()
		p, err := Parse(m)
		check := Validate(m)
		if p != nil || err == nil || check == nil || err.Error() != check.Error() || strings.Contains(err.Error(), "USER-DATA") {
			t.Fatalf("bad profile accepted or unredacted error: %v", err)
		}
	}
	for key, values := range map[string][]any{
		"schema":     {nil, 1, float64(1), "1", json.Number("2")},
		"baud":       {json.Number("12345"), json.Number("9600.0"), json.Number("09600")},
		"timeout_ms": {json.Number("199"), json.Number("10001")},
		"id":         {"", "USER-DATA", "-x", "a/b", strings.Repeat("x", 49)},
		"version":    {"", "1 2", 1, strings.Repeat("x", 33)},
		"name":       {"", "x\n", "x\u202e", strings.Repeat("字", 65)},
		"actions":    {nil, []any{}, []any{"USER-DATA"}, make([]any, 33)},
		"USER-DATA":  {true},
	} {
		for _, value := range values {
			m := example(t, "board")
			m[key] = value
			reject(m)
		}
	}
	m := example(t, "board")
	m["actions"] = []any{first(m), first(m)}
	reject(m)
	for key, values := range map[string][]any{
		"id":        {"driver", "flash", "Power", "reset", "wake", "power-on", "power-off", "enter-download"},
		"label":     {"", "\t", strings.Repeat("a", 65)},
		"format":    {"raw", "hex", "Text"},
		"send":      {"", "{value}\n", "{unit", "{USER-DATA}", "\x00", "{crc16}", "汉字", "}"},
		"expect":    {"", "{value}", "{value}{value}\n", "{value} V", "{value}\nX", strings.Repeat("x", 208) + "{value}\r"},
		"unit":      {"", nil, false, "A\tV", strings.Repeat("A", 17)},
		"USER-DATA": {true},
	} {
		for _, value := range values {
			m := example(t, "meter")
			first(m)[key] = value
			reject(m)
		}
	}
	for _, template := range []string{" ", "F", "0xFF", "F F", "A{slot}", "{crc16}", "00 {crc16} AA",
		"AA{crc16}{crc16}", "{value}", strings.Repeat("AB", 257)} {
		m := example(t, "relay")
		first(m)["send"] = template
		reject(m)
	}
	m = example(t, "board")
	first(m)["unit"] = "V"
	reject(m)
}
