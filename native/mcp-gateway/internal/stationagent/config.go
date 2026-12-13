//go:build decklab_registry_slice

package stationagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

const (
	Engine       = "praisonai-rust"
	defaultURL   = "https://api.deepseek.com"
	defaultModel = "deepseek-flash"
)

var slots = make(chan struct{}, 2)
var settingsMu sync.Mutex
var initialRevision = NewID()
var badURLChars = regexp.MustCompile(`[\x00-\x20\x7f\\]`)

type Model struct {
	transport                     *http.Transport
	Name                          string
	endpoint, key, revision, root string
}

func endpoint(value string) string { return stationapi.AgentEndpoint(value) }
func sameOrigin(a, b string) bool {
	x, err := url.Parse(a)
	if err != nil {
		return false
	}
	y, err := url.Parse(b)
	if err != nil {
		return false
	}
	return strings.EqualFold(x.Hostname(), y.Hostname()) && first(x.Port(), "443") == first(y.Port(), "443")
}
func validKey(k string) bool { return stationapi.AgentKey(k) }
func packagedURL(root string) string {
	if root == "" {
		return ""
	}
	edition, e := os.ReadFile(filepath.Join(root, "release-edition.txt"))
	if e != nil || strings.TrimSpace(string(edition)) != "internal" {
		return ""
	}
	path := filepath.Join(root, "station-defaults.json")
	fi, e := os.Lstat(path)
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > 32768 {
		return ""
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		return ""
	}
	v, e := strictjson.Decode(bytes.TrimPrefix(raw, []byte{239, 187, 191}))
	if e != nil {
		return ""
	}
	for k, v := range obj(v) {
		if k != "DECKLAB_DEVICE_AGENT_URL" && k != "DECKLAB_IMAGE_INTERNAL_BROWSE" || str(v) == "" || strings.ContainsRune(str(v), 0) {
			return ""
		}
	}
	return str(obj(v)["DECKLAB_DEVICE_AGENT_URL"])
}
func settings(base, root string) *Model {
	m := &Model{Name: first(os.Getenv("DECKLAB_DEVICE_AGENT_MODEL"), defaultModel), root: root, revision: initialRevision}
	raw, e := stationowner.ReadPrivate(filepath.Join(base, "device-agent.json"), 32768)
	if e == nil {
		data, e := strictjson.Decode(raw)
		d := obj(data)
		if e == nil && validKey(str(d["key"])) && endpoint(str(d["url"])) != "" {
			m.endpoint = endpoint(str(d["url"]))
			m.key = str(d["key"])
			if idPattern.MatchString(str(d["revision"])) {
				m.revision = str(d["revision"])
			}
			return m
		}
	}
	u, ok := os.LookupEnv("DECKLAB_DEVICE_AGENT_URL")
	if !ok {
		u = packagedURL(root)
	}
	m.endpoint = endpoint(first(u, defaultURL))
	if m.endpoint == "" {
		m.endpoint = endpoint(defaultURL)
	} else if os.IsNotExist(e) {
		// An unreadable saved model is not an invitation to send terminal
		// output or screenshots to the environment's fallback provider.
		key := os.Getenv("DECKLAB_DEVICE_AGENT_KEY")
		if validKey(key) {
			m.key = key
		}
	}
	return m
}
func ModelConfig(base, root string) (*Model, error) {
	m := settings(base, root)
	if m.key == "" {
		return nil, fail(503, "设备助手尚未配置")
	}
	return m, nil
}
func ModelStatus(base, root string) Object {
	m := settings(base, root)
	configured := m.key != ""
	state := "unconfigured"
	if configured {
		state = "ready"
	}
	return Object{"available": configured, "configured": configured, "url": m.endpoint, "runtime": state, "model_url_guard": true, "config_revision": m.revision}
}
func SaveModel(base, root string, d Object) (string, error) {
	invalid := fail(400, "设备助手模型配置无效")
	for k := range d {
		if !slices.Contains([]string{"url", "expected_url", "key", "client_id", "expected_revision", "request_id"}, k) {
			return "", invalid
		}
	}
	u := endpoint(str(d["url"]))
	if u == "" {
		return "", invalid
	}
	old, guard := d["expected_url"]
	if guard && endpoint(str(old)) == "" {
		return "", invalid
	}
	rev, expected := str(d["request_id"]), str(d["expected_revision"])
	_, hasID := d["request_id"]
	_, hasExpected := d["expected_revision"]
	if hasID || hasExpected {
		if CheckID(rev, expected) != nil || rev == expected {
			return "", invalid
		}
	} else {
		rev = NewID()
	}
	key, ok := d["key"].(string)
	if _, exists := d["key"]; exists && !ok {
		return "", invalid
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	path := filepath.Join(base, "device-agent.json")
	lock, e := stationowner.AcquireFile(path + ".lock")
	if e != nil {
		return "", fail(503, "模型配置暂不可写")
	}
	defer lock.Close()
	previous := settings(base, root)
	if expected != "" && previous.revision != expected {
		return "", fail(409, "模型配置已变化，请核对当前配置后再保存")
	}
	if guard && previous.endpoint != endpoint(str(old)) {
		return "", fail(409, "模型地址已变化，请核对当前地址后再保存")
	}
	if key == "" && sameOrigin(u, previous.endpoint) {
		key = previous.key
	}
	if !validKey(key) {
		return "", invalid
	}
	b, _ := json.Marshal(Object{"url": u, "key": key, "revision": rev})
	if stationowner.ReplacePrivate(path, b, nil) != nil {
		return "", fail(503, "无法保存模型配置")
	}
	return rev, nil
}
func (m *Model) setThinking(body Object) {
	u, _ := url.Parse(m.endpoint)
	if u != nil && strings.EqualFold(u.Hostname(), "api.deepseek.com") {
		body["thinking"] = Object{"type": "disabled"}
	}
}
func (m *Model) redact(s string) string {
	if m.key != "" {
		s = strings.ReplaceAll(s, m.key, "…")
	}
	return s
}
func imageMessage(text, image string) Object {
	return Object{"role": "user", "content": []Object{{"type": "text", "text": text}, {"type": "image_url", "image_url": Object{"url": "data:image/png;base64," + image}}}}
}
func (m *Model) Ready(ctx context.Context) error {
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		return fail(409, "设备助手正在处理其他请求，请稍后重试")
	}
	palette := map[string]color.RGBA{"red": {255, 0, 0, 255}, "green": {0, 255, 0, 255}, "blue": {0, 0, 255, 255}, "yellow": {255, 255, 0, 255}}
	names := []string{"red", "green", "blue", "yellow"}
	order := slices.Clone(names)
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for i := range order {
		idx, e := rand.Int(rand.Reader, big.NewInt(int64(len(order)-i)))
		if e != nil {
			return e
		}
		j := i + int(idx.Int64())
		order[i], order[j] = order[j], order[i]
		x, y := i%2*64, i/2*64
		draw.Draw(img, image.Rect(x, y, x+64, y+64), image.NewUniform(palette[order[i]]), image.Point{}, draw.Src)
	}
	var buf bytes.Buffer
	if e := png.Encode(&buf, img); e != nil {
		return e
	}
	message := imageMessage("Call report_colors once. Give the four colors in reading order: top left, top right, bottom left, bottom right. Do not guess.", base64.StdEncoding.EncodeToString(buf.Bytes()))
	params := Object{"type": "object", "properties": Object{"colors": Object{"type": "array", "minItems": 4, "maxItems": 4, "items": Object{"type": "string", "enum": names}}}, "required": []string{"colors"}}
	body := Object{"model": m.Name, "max_tokens": 160, "parallel_tool_calls": false, "messages": []Object{message}, "tools": []Object{{"type": "function", "function": Object{"name": "report_colors", "description": "Report the colors visible in the image.", "parameters": params}}}}
	m.setThinking(body)
	res, e := m.Request(ctx, body)
	if e != nil {
		return e
	}
	choices := objects(res["choices"])
	if len(choices) > 0 {
		calls := objects(obj(choices[0]["message"])["tool_calls"])
		if len(calls) == 1 {
			f := obj(calls[0]["function"])
			args, e := strictjson.Decode([]byte(str(f["arguments"])))
			if f["name"] == "report_colors" && e == nil && jsonText(args) == jsonText(Object{"colors": order}) {
				return nil
			}
		}
	}
	return modelError("visual-contract", "模型未能读出样图并按要求调用工具")
}
func modelError(code, message string) *Error { return &Error{502, message, Object{"code": code}} }
func httpError(code int) *Error {
	msg := map[int]string{401: "请检查模型 API Key", 403: "请检查模型访问权限", 404: "请检查模型和 API 地址", 429: "模型已限流或额度不足"}
	e := modelError("http", fmt.Sprintf("模型服务返回 HTTP %d · %s", code, first(msg[code], "请检查模型服务状态")))
	e.Details["http_status"] = code
	return e
}
