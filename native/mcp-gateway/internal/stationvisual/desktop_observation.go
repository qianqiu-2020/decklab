//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationshell"
)

var textExpected = map[string]string{"keyboard": "abc", "codium": "你好", "writer": "升级验证"}
var soundClients = map[string][]string{
	"music": {"gnome-music", "gnome music", "org.gnome.music"},
	"mpv":   {"mpv"}, "firefox": {"firefox", "firefox-esr"},
	"mute": nil, "volume": nil, "balance": nil,
}
var checkTextPath = regexp.MustCompile("^/tmp/decklab-check-[a-z0-9_]{8,24}/check[.]txt$")
var checkDirectory = regexp.MustCompile("^[0-9]+:[0-9]+$")
var checkFile = regexp.MustCompile("^[0-9]+:[0-9]+:[0-9]+$")

const (
	background = "org.gnome.desktop.background/"
	keyboard   = "org.gnome.desktop.a11y.applications/screen-keyboard-enabled"
)

func settingsKeys(probe string) []string {
	switch probe {
	case "keyboard":
		return []string{keyboard}
	case "solid", "image", "wallpaper":
		return []string{background + "picture-uri", background + "picture-uri-dark", background + "picture-options", background + "primary-color", background + "secondary-color", background + "color-shading-type", "org.gnome.desktop.screensaver/picture-uri"}
	}
	return nil
}

type desktopObservation struct {
	probe                      string
	proof                      Object
	execute                    func(string, string, ...string) (Object, error)
	file, directory, signature string
	selected, imported         string
	prior                      []string
	original, observed         Object
	audio                      stationcases.AudioSnapshot
}

func targetCommand(source string, args ...string) string {
	line := "/usr/bin/python3 -I -c " + stationshell.Quote(source)
	for _, a := range args {
		line += " " + stationshell.Quote(a)
	}
	return line
}

func (w *execution) observation(ctx context.Context, probe string) *desktopObservation {
	p := Object{"probe": probe, "boot_id": w.login.boot, "session": w.login.session, "tasks": []any{}, "task_receipts": []Object{}, "confirmed": false, "cleanup_confirmed": false}
	w.record["desktop_check"] = p
	f := &fixtureBoard{backend: w.backend, record: Object{"tasks": []Object{}}}
	f.checkpoint = func() error {
		receipts := rows(f.record["tasks"])
		tasks := []any{}
		for _, r := range receipts {
			if id := str(r, "task_id"); id != "" {
				tasks = append(tasks, id)
			}
		}
		p["tasks"], p["task_receipts"] = tasks, receipts
		return w.checkpoint()
	}
	return &desktopObservation{probe: probe, proof: p, execute: func(label, source string, args ...string) (Object, error) {
		if ctx.Err() != nil || f.unknown || w.backend.usb == nil || w.backend.usb.unconfirmed || w.login.boot != p["boot_id"] || w.login.session != p["session"] {
			return nil, problem(409, "原桌面或读回任务未确认，已停止操作")
		}
		if err := w.backend.Check(ctx); err != nil {
			return nil, err
		}
		stdout, e := f.command(ctx, w.login.userCommand(targetCommand(source, args...)), "desktop-"+label)
		if e != nil {
			if f.unknown {
				p["unconfirmed"] = true
			}
			return nil, e
		}
		var data Object
		if receipts := rows(f.record["tasks"]); len(receipts) == 0 || receipts[len(receipts)-1]["outcome"] != "observed" {
			p["unconfirmed"] = true
			return nil, problem(409, "桌面读回未取得命令执行结果，请核对原任务")
		}
		if json.Unmarshal([]byte(stdout), &data) != nil || data == nil {
			return nil, problem(409, "桌面读回格式无效，请核对原任务")
		}
		return data, nil
	}}
}

func (o *desktopObservation) sound(phase string) (stationcases.AudioSnapshot, error) {
	data, e := o.execute("audio-"+phase, soundRead, soundClients[o.probe]...)
	if e != nil {
		return stationcases.AudioSnapshot{}, e
	}
	s, ok := stationcases.ReadAudioSnapshot(data)
	if !ok {
		return s, problem(409, "未核实默认输出设备和左右声道音量")
	}
	o.proof[phase] = data
	return s, nil
}
func jsonValue(v any) string { b, _ := json.Marshal(v); return string(b) }
func (o *desktopObservation) restoreSound() error {
	current, e := o.sound("after")
	if e != nil {
		return e
	}
	before := o.audio
	if before.Restored(current) {
		return nil
	}
	if len(soundClients[o.probe]) > 0 || current.Streams != 0 || current.Sink != before.Sink || current.Serial != before.Serial || !reflect.DeepEqual(o.proof["observed"], o.proof["after"]) {
		return problem(409, "当前仍在播放或音频设备、音量已变化，未改写音量")
	}
	if _, e = o.execute("audio-restore", soundRestore, fmt.Sprint(before.Sink), fmt.Sprint(before.Serial), jsonValue(current.Mute), jsonValue(current.Volume), jsonValue(before.Volume)); e != nil {
		return e
	}
	current, e = o.sound("after")
	if e != nil {
		return e
	}
	if !before.Restored(current) {
		return problem(409, "未确认默认输出音量已恢复")
	}
	return nil
}

// Only the hashes of the three observations belong in the run. Keep the
// distinction between an explicit value and the schema default.
func (o *desktopObservation) settings(phase string) (Object, error) {
	keys := settingsKeys(o.probe)
	out, e := o.execute("settings-"+phase, settingsRead, keys...)
	if e != nil {
		return nil, e
	}
	invalid := problem(409, "未核实专用账号的桌面设置")
	for _, key := range keys {
		pair, _ := out[key].([]any)
		if len(pair) != 2 {
			return nil, invalid
		}
		if pair[0] != nil {
			if v, ok := pair[0].(string); !ok || len(v) > 384 {
				return nil, invalid
			}
		}
		if key == keyboard {
			if _, ok := pair[1].(bool); !ok {
				return nil, invalid
			}
		} else if v, ok := pair[1].(string); !ok || len(v) > 384 {
			return nil, invalid
		}
	}
	if o.probe != "keyboard" {
		if _, ok := out["dark"].(bool); !ok {
			return nil, invalid
		}
	}
	if phase != "current" {
		o.proof[phase+"_settings"] = digest([]byte(jsonValue(out)))
	}
	return out, nil
}
func selectedURI(s Object) string {
	key := background + "picture-uri"
	if s["dark"] == true {
		key += "-dark"
	}
	return s[key].([]any)[1].(string)
}
func (o *desktopObservation) settingsMatch() (bool, error) {
	s := o.observed
	if o.probe == "keyboard" {
		return s[keyboard].([]any)[1] == true, nil
	}
	if s["dark"] != o.original["dark"] {
		return false, nil
	}
	if o.probe == "solid" {
		return s[background+"picture-options"].([]any)[1] == "none" && s[background+"color-shading-type"].([]any)[1] == "solid" &&
			s[background+"primary-color"].([]any)[1] != o.original[background+"primary-color"].([]any)[1], nil
	}
	uri := selectedURI(s)
	if uri == "" || uri == selectedURI(o.original) || s[background+"picture-options"].([]any)[1] == "none" {
		return false, nil
	}
	if o.probe == "wallpaper" {
		// A user import is a different test. Only accept system wallpaper paths.
		u, err := url.Parse(uri)
		return err == nil && u.Scheme == "file" && u.Host == "" && path.Clean(u.Path) == u.Path &&
			(strings.HasPrefix(u.Path, "/usr/share/backgrounds/") || strings.HasPrefix(u.Path, "/usr/share/desktop-base/")), nil
	}
	meta, e := o.execute("picture-check", pictureCheck, desktopFixtures["release-image.png"], uri)
	if e != nil {
		return false, e
	}
	if id := str(meta, "imported"); id != "" && !slices.Contains(o.prior, id) {
		if !checkFile.MatchString(id) {
			return false, problem(409, "未能核对新导入的测试背景")
		}
		o.imported, o.selected = id, uri
	}
	ok := meta["matches"] == true
	o.proof["image_matches"] = ok
	return ok, nil
}
func (o *desktopObservation) pictures() ([]string, error) {
	meta, e := o.execute("picture-list", pictureList, desktopFixtures["release-image.png"])
	if e != nil {
		return nil, e
	}
	items, ok := meta["files"].([]any)
	if !ok {
		return nil, problem(409, "未核实原背景图清单")
	}
	var ids []string
	for _, i := range items {
		id, _ := i.(string)
		if !checkFile.MatchString(id) {
			return nil, problem(409, "未核实原背景图标识")
		}
		ids = append(ids, id)
	}
	return ids, nil
}
func (o *desktopObservation) restoreSettings() error {
	current, e := o.settings("current")
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(o.original, current) && !reflect.DeepEqual(o.observed, current) {
		return problem(409, "采样后桌面偏好已改变，未覆盖当前设置")
	}
	for _, key := range settingsKeys(o.probe) {
		if !reflect.DeepEqual(o.original[key], current[key]) {
			if _, e = o.execute("settings-restore", settingsRestore, key, jsonValue([]any{o.original[key].([]any)[0], current[key]})); e != nil {
				return e
			}
		}
	}
	after, e := o.settings("restored")
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(o.original, after) {
		return problem(409, "桌面偏好未恢复，请核对原设置")
	}
	if o.probe == "image" {
		if o.imported != "" {
			if _, e = o.execute("picture-remove", pictureCheck, desktopFixtures["release-image.png"], o.selected, o.imported); e != nil {
				return e
			}
		}
		files, e := o.pictures()
		if e != nil {
			return e
		}
		if !slices.Equal(o.prior, files) {
			return problem(409, "本次导入的背景图仍需核对")
		}
	}
	return nil
}

func (o *desktopObservation) start(steps string) (string, error) {
	if _, ok := soundClients[o.probe]; ok {
		s, e := o.sound("before")
		if e != nil {
			return "", e
		}
		if !s.Ready() {
			return "", problem(409, "请选择未静音、空闲且左右声道音量非零的测试输出")
		}
		o.audio = s
	}
	if len(settingsKeys(o.probe)) > 0 {
		v, e := o.settings("original")
		if e != nil {
			return "", e
		}
		if o.probe == "keyboard" && v[keyboard].([]any)[1] != false {
			return "", problem(409, "此项需从屏幕键盘关闭状态开始")
		}
		o.original = v
		if o.probe == "image" {
			if o.prior, e = o.pictures(); e != nil {
				return "", e
			}
		}
	}
	if textExpected[o.probe] != "" {
		data, e := o.execute("text-new", newTextFile)
		if e != nil {
			return "", e
		}
		o.file, o.directory = str(data, "path"), str(data, "identity")
		if !checkTextPath.MatchString(o.file) || !checkDirectory.MatchString(o.directory) {
			return "", problem(409, "未能确认本轮专用测试目录")
		}
		o.proof["test_file"] = o.file
		steps = strings.ReplaceAll(steps, "{file}", o.file)
	}
	return steps, nil
}

func (o *desktopObservation) observe() error {
	confirmed := true
	if o.file != "" {
		data, e := o.execute("text-check", textFile, o.file, o.directory, textExpected[o.probe])
		if e != nil {
			return e
		}
		sig := str(data, "signature")
		if sig != "none" && !checkFile.MatchString(sig) {
			return problem(409, "本轮临时文档身份不确定，已保留供核对")
		}
		o.signature = sig
		confirmed = o.signature != "none" && data["matches"] == true
		o.proof["file_matches"] = confirmed
	}
	if o.original != nil {
		var e error
		if o.observed, e = o.settings("changed"); e != nil {
			return e
		}
		ok, e := o.settingsMatch()
		if e != nil {
			return e
		}
		confirmed = confirmed && ok
	}
	if _, ok := soundClients[o.probe]; ok {
		after, e := o.sound("observed")
		if e != nil {
			return e
		}
		confirmed = o.audio.Observed(o.probe, after)
	}
	if o.probe == "about" {
		os, e := o.execute("version", osRead)
		if e != nil {
			return e
		}
		confirmed = os["os"] == "debian" && os["version"] == "13"
		if confirmed {
			o.proof["os"], o.proof["version"] = "debian", "13"
		}
	}
	o.proof["confirmed"] = confirmed
	return nil
}

func (o *desktopObservation) finish() error {
	if o.original != nil {
		if e := o.restoreSettings(); e != nil {
			return e
		}
	}
	if o.file != "" {
		if o.signature == "" {
			return problem(409, "测试文档未读回，保留原目录供核对")
		}
		if _, e := o.execute("text-remove", textFile, o.file, o.directory, textExpected[o.probe], o.signature); e != nil {
			return e
		}
	}
	if _, ok := soundClients[o.probe]; ok {
		if e := o.restoreSound(); e != nil {
			return e
		}
	}
	o.proof["cleanup_confirmed"] = true
	return nil
}
