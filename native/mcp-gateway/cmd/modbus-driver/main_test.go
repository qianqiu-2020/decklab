package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
)

const describe = "{\"jsonrpc\":\"2.0\",\"id\":\"describe\",\"method\":\"driver.describe\",\"params\":{\"protocol\":1}}\n"

func executeRequest(t *testing.T, binding params) string {
	t.Helper()
	data, err := json.Marshal(request{Version: "2.0", ID: "execute", Method: "control.execute", Params: binding})
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func bindingForTest() params {
	port := "/dev/relay-fixture"
	if runtime.GOOS == "windows" {
		port = "COM12"
	}
	return params{Protocol: 1, Serial: "BOARD", Controller: "relay-test", Action: "reset", Port: port, Slot: 279}
}

func TestRelayWireFrame(t *testing.T) {
	for _, test := range []struct {
		unit, slot int
		want       string
	}{
		{1, 1, "01050000ff008c3a"},
		{3, 279, "03050116ff006de0"},
		{247, 65536, "f705ffffff009888"},
	} {
		got := coilFrame(test.unit, test.slot)
		if hex.EncodeToString(got[:]) != test.want {
			t.Errorf("coil frame for unit %d slot %d = %x, want %s", test.unit, test.slot, got, test.want)
		}
	}
}

func TestDriverDescribesThenExecutesOnce(t *testing.T) {
	binding := bindingForTest()
	config := options{controller: "relay-test", unit: 3, baud: 19200}
	req := executeRequest(t, binding)
	var output bytes.Buffer
	calls := 0
	code := serve(strings.NewReader(describe+req+req), &output, config, func(port string, baud int, frame [8]byte) error {
		calls++
		if port != binding.Port || baud != 19200 || hex.EncodeToString(frame[:]) != "03050116ff006de0" {
			t.Fatalf("wrong control target: %q %d %x", port, baud, frame)
		}
		return nil
	})
	if code != 0 || calls != 1 {
		t.Fatalf("serve code=%d calls=%d", code, calls)
	}
	dec := json.NewDecoder(&output)
	var hello, actual rpcReply
	if err := dec.Decode(&hello); err != nil || hello.ID != "describe" || hello.Error != nil {
		t.Fatalf("invalid handshake: %+v %v", hello, err)
	}
	if err := dec.Decode(&actual); err != nil || actual.ID != "execute" || actual.Error != nil {
		t.Fatalf("invalid receipt: %+v %v", actual, err)
	}
	result, ok := actual.Result.(map[string]any)
	if !ok || result["outcome"] != "acknowledged" {
		t.Fatalf("invalid result: %+v", actual)
	}
	receipt, ok := result["receipt_id"].(string)
	id, err := hex.DecodeString(receipt)
	if !ok || err != nil || len(id) != 16 {
		t.Fatalf("invalid receipt ID: %+v", actual)
	}
}

func TestMalformedOrIncompleteRequestsDoNotReachRelay(t *testing.T) {
	binding := bindingForTest()
	badSlot := binding
	badSlot.Slot = 0
	badController := binding
	badController.Controller = "other"
	badPort := binding
	badPort.Port = "relative"
	valid := describe + executeRequest(t, binding)
	for _, input := range []string{
		executeRequest(t, binding),
		describe + executeRequest(t, badSlot),
		describe + executeRequest(t, badController),
		describe + executeRequest(t, badPort),
		strings.TrimSuffix(valid, "\n"),
		describe + strings.Repeat(" ", maxFrame) + "\n",
	} {
		var output bytes.Buffer
		if code := serve(strings.NewReader(input), &output, options{controller: "relay-test"},
			func(string, int, [8]byte) error {
				t.Fatal("invalid request was sent to the serial transport")
				return nil
			}); code != 2 {
			t.Errorf("server code %d, want 2", code)
		}
	}
}

func TestRelayErrorDoesNotReturnReceiptOrRawError(t *testing.T) {
	req := describe + executeRequest(t, bindingForTest())
	var output bytes.Buffer
	code := serve(strings.NewReader(req), &output, options{controller: "relay-test"}, func(string, int, [8]byte) error {
		return errors.New("local transport detail")
	})
	text := output.String()
	if code != 1 || !strings.Contains(text, "-32000") || strings.Contains(text, "receipt_id") ||
		strings.Contains(text, "local transport detail") {
		t.Fatalf("invalid transport error: %d %s", code, text)
	}
}
