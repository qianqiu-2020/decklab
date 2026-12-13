package stationflash

import (
	"bytes"
	"decklab/mcp-gateway/internal/stationconfig"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	secretText      = regexp.MustCompile(`(?i)://|(?:password|token|authorization|cookie|secret)(?:$|[^\pL\pN_])`)
	usbWait         = regexp.MustCompile(`^wait-usb (?:0x)?([0-9a-fA-F]{1,4}) ([A-Za-z0-9,._-]{1,100})(?: ([0-9]{1,2}))?$`)
	varRead         = regexp.MustCompile(`^getvar ([^ :]+)$`)
	wireCommand     = regexp.MustCompile(`^[ -~]{1,256}$`)
	artifactPattern = regexp.MustCompile(`^[0-9a-f]{24}$`)
)

func SafeText(s string) bool { return !secretText.MatchString(s) }
func SequenceName(s string) bool {
	return strings.TrimSpace(s) != "" && len(strings.TrimSpace(s)) <= 240 && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 && SafeText(s)
}
func FileReference(name string) bool {
	if len(name) > 240 || !SequenceName(name) || strings.ContainsAny(name, "\\:\"<>|?*") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}

type Wait struct {
	ProductID int      `json:"product_id"`
	Version   string   `json:"version_ic"`
	Stage     string   `json:"stage"`
	Seconds   int      `json:"seconds"`
	Stages    []string `json:"stages"`
}
type Step struct {
	Command string `json:"command,omitempty"`
	File    string `json:"artifact_id,omitempty"`
	Wait    *Wait  `json:"wait_usb,omitempty"`
}

func invalidLine(index int, message string) error {
	return &Failure{Status: 400, Message: fmt.Sprintf("第 %d 行%s", index, message)}
}

// Parse a bounded sequence into literal USB operations. There is no shell
// expansion. A stage always points to an artifact by its workspace alias.
func ParseSequence(script string, files map[string]string) ([]Step, string, error) {
	bad := &Failure{Status: 400, Message: "Fastboot 命令序列需要 1–100 步"}
	if len(script) > 32<<10 || len(files) > 100 {
		return nil, "", bad
	}
	for name, id := range files {
		if !FileReference(name) || !artifactPattern.MatchString(id) {
			return nil, "", &Failure{Status: 400, Message: "Fastboot 文件清单无效"}
		}
	}
	var steps []Step
	var commands []string
	for i, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(steps) >= 100 {
			return nil, "", bad
		}
		wire := strings.TrimPrefix(line, "fastboot ")
		verb := wire
		if n := strings.IndexAny(verb, ": "); n >= 0 {
			verb = verb[:n]
		}
		var step Step
		switch strings.ToLower(verb) {
		case "download":
			id := strings.TrimPrefix(wire, "download ")
			if !artifactPattern.MatchString(id) {
				return nil, "", invalidLine(i+1, "需要 download 和已上传的文件编号")
			}
			step.File = id
		case "stage":
			name := strings.TrimPrefix(wire, "stage ")
			if len(name) > 2 && name[0] == '"' && name[len(name)-1] == '"' {
				name = name[1 : len(name)-1]
			}
			if step.File = files[name]; wire == "stage" || step.File == "" {
				return nil, "", invalidLine(i+1, "引用的文件不在工作区，请先添加文件")
			}
		case "wait-usb":
			args := usbWait.FindStringSubmatch(wire)
			if args == nil || len(steps) == 0 {
				return nil, "", invalidLine(i+1, "需要前序命令、USB 产品编号、启动阶段和超时")
			}
			product, _ := strconv.ParseUint(args[1], 16, 16)
			stage := strings.ToLower(args[2])
			seconds := 20
			if args[3] != "" {
				seconds, _ = strconv.Atoi(args[3])
			}
			if product == 0 || stage != "bootrom" && stage != "spl" && stage != "uboot" || seconds < 1 || seconds > 60 {
				return nil, "", invalidLine(i+1, "需要有效的启动阶段（bootrom、spl 或 uboot）和 1–60 秒超时")
			}
			step.Wait = &Wait{int(product), args[2], args[2], seconds, []string{stage}}
		default:
			if match := varRead.FindStringSubmatch(wire); match != nil {
				wire = "getvar:" + match[1]
			}
			if strings.EqualFold(verb, "upload") || strings.HasPrefix(wire, "-") || !wireCommand.MatchString(wire) || !SafeText(wire) {
				return nil, "", invalidLine(i+1, "不是可记录的 Fastboot 命令，请勿填写凭据或主机文件路径")
			}
			step.Command = wire
		}
		steps = append(steps, step)
		commands = append(commands, line)
	}
	if len(steps) == 0 {
		return nil, "", bad
	}
	return steps, strings.Join(commands, "\n"), nil
}

func CompactDigest(doc any) string {
	var b bytes.Buffer
	if json.Compact(&b, stationconfig.Canonical(doc)) != nil {
		return ""
	}
	return checksum(b.Bytes())
}
