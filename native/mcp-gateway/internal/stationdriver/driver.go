// Package stationdriver runs the local transport for an installed board driver.
package stationdriver

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

const (
	maxFrame    = 8 * 1024
	maxProgress = 16
)

var (
	errFrame    = errors.New("invalid board driver frame")
	errDriver   = errors.New("installed board driver transport failed")
	name        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$`)
	receiptName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

type object = map[string]any

func frame(reader *bufio.Reader) (object, error) {
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) > maxFrame || !utf8.Valid(line) {
		return nil, errFrame
	}
	value, err := strictjson.Decode(line)
	message, ok := value.(object)
	if err != nil || !ok || message["jsonrpc"] != "2.0" {
		return nil, errFrame
	}
	return message, nil
}

func keys(value object, fields ...string) bool {
	if len(value) != len(fields) {
		return false
	}
	for _, field := range fields {
		if _, ok := value[field]; !ok {
			return false
		}
	}
	return true
}

func integer(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	count, err := number.Int64()
	return count, err == nil
}

func protocol(params object) bool {
	version, ok := integer(params["protocol"])
	return ok && version == 1
}

func request(reader *bufio.Reader, id, method string) (object, object, error) {
	message, err := frame(reader)
	params, ok := message["params"].(object)
	if err != nil || !ok || !keys(message, "jsonrpc", "id", "method", "params") ||
		message["id"] != id || message["method"] != method || !protocol(params) {
		return nil, nil, errFrame
	}
	return message, params, nil
}

func result(message object, id string) (object, bool) {
	value, ok := message["result"].(object)
	return value, ok && keys(message, "jsonrpc", "id", "result") && message["id"] == id
}

func description(value object) ([]string, bool) {
	id, _ := value["id"].(string)
	raw, ok := value["actions"].([]any)
	if !keys(value, "id", "protocol", "actions") || !protocol(value) || !name.MatchString(id) || !ok || len(raw) == 0 {
		return nil, false
	}
	actions := make([]string, 0, len(raw))
	for _, value := range raw {
		action, ok := value.(string)
		if !ok || !name.MatchString(action) || slices.Contains(actions, action) {
			return nil, false
		}
		actions = append(actions, action)
	}
	return actions, true
}

func progress(message object, lastDone, lastTotal int64) (int64, int64, bool) {
	value, ok := message["params"].(object)
	if !ok || !keys(message, "jsonrpc", "method", "params") || message["method"] != "control.progress" ||
		!keys(value, "id", "done", "total") || value["id"] != "execute" {
		return 0, 0, false
	}
	done, okDone := integer(value["done"])
	total, okTotal := integer(value["total"])
	valid := okDone && okTotal && 0 <= done && done <= total && 0 < total && total <= 65536 &&
		done > lastDone && (lastTotal == 0 || lastTotal == total)
	return done, total, valid
}

func acknowledged(value object) bool {
	if value["outcome"] != "acknowledged" {
		return false
	}
	if keys(value, "outcome") {
		return true
	}
	receipt, ok := value["receipt_id"].(string)
	return ok && keys(value, "outcome", "receipt_id") && receiptName.MatchString(receipt)
}

func execute(parent, driver *bufio.Reader, child, output *json.Encoder, actions []string) error {
	message, params, err := request(parent, "execute", "control.execute")
	action, _ := params["action"].(string)
	if err != nil || !keys(params, "protocol", "serial", "controller", "slot", "port", "action") ||
		!slices.Contains(actions, action) {
		return errFrame
	}
	if child.Encode(message) != nil {
		return errDriver
	}
	lastDone, lastTotal := int64(-1), int64(0)
	for index := range maxProgress + 1 {
		message, err := frame(driver)
		if err != nil {
			return err
		}
		if value, ok := result(message, "execute"); ok {
			if !acknowledged(value) {
				return errFrame
			}
			return output.Encode(message)
		}
		done, total, ok := progress(message, lastDone, lastTotal)
		if index == maxProgress || !ok || output.Encode(message) != nil {
			return errFrame
		}
		lastDone, lastTotal = done, total
	}
	return errFrame
}

// Run is started inside the station's existing helper process group or Job
// Object. The driver inherits that scope and the collector verifies cleanup.
func Run(input io.Reader, output io.Writer, argv []string) error {
	if len(argv) == 0 || len(argv) > 64 || !filepath.IsAbs(argv[0]) {
		return errDriver
	}
	for _, arg := range argv {
		if strings.ContainsRune(arg, 0) || utf8.RuneCountInString(arg) > 4096 {
			return errDriver
		}
	}
	parent := bufio.NewReaderSize(input, maxFrame)
	message, params, err := request(parent, "describe", "driver.describe")
	if err != nil || !keys(params, "protocol") {
		return errFrame
	}
	command := driverCommand(argv)
	stdin, err := command.StdinPipe()
	if err != nil {
		return errDriver
	}
	defer stdin.Close()
	stdout, err := command.StdoutPipe()
	if err != nil {
		return errDriver
	}
	defer stdout.Close()
	if command.Start() != nil {
		return errDriver
	}
	defer func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	}()
	child, parentReply := json.NewEncoder(stdin), json.NewEncoder(output)
	if child.Encode(message) != nil {
		return errDriver
	}
	driver := bufio.NewReaderSize(stdout, maxFrame)
	message, err = frame(driver)
	value, ok := result(message, "describe")
	actions, valid := description(value)
	if err != nil || !ok || !valid || parentReply.Encode(message) != nil {
		return errFrame
	}
	return execute(parent, driver, child, parentReply, actions)
}
