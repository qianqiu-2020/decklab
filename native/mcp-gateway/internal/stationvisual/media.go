//go:build decklab_registry_slice

package stationvisual

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationshell"
)

const releaseIdentity = `set -eu; export LC_ALL=C; rows=$(dpkg-query -W -f='${Package} ${Version} ${Architecture} ${db:Status-Abbrev}\n'); printf '%s\n' "$rows" | awk '$4 ~ /^ii/ {print $1, $2, $3}' | sort | sha256sum; uname -r; cat /proc/sys/kernel/random/boot_id`

func (f *fixtureBoard) releaseIdentity(ctx context.Context, phase string) error {
	stdout, e := f.command(ctx, releaseIdentity, "verify-release-"+phase)
	if f.unknown {
		return e
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if e != nil || len(lines) != 3 || len(strings.Fields(lines[0])) == 0 || !digestPattern.MatchString(strings.Fields(lines[0])[0]) || lines[1] == "" || !fits(lines[1], 256) || !bootPattern.MatchString(lines[2]) {
		f.record["error"] = "未读取到完整的板上包集、内核和启动编号"
	} else {
		m := Object{"package_set_sha256": strings.Fields(lines[0])[0], "kernel_release": lines[1], "boot_id": lines[2]}
		f.record[phase] = m
		if phase == "after" && !maps.Equal(m, obj(f.record, "before")) {
			f.record["error"] = "运行前后的包集、内核或启动编号发生变化"
		}
	}
	return f.checkpoint()
}

const mediaProbe = `test "$(id -u "$user")" -ge 1000
cat /proc/sys/kernel/random/boot_id
for sid in $(loginctl list-sessions --no-legend | awk '{print $1}'); do
 test "$(loginctl show-session "$sid" -p Name --value)" = "$user" || continue
 test "$(loginctl show-session "$sid" -p Class --value)" = user || continue
 test "$(loginctl show-session "$sid" -p Type --value)" = wayland || continue
 test "$(loginctl show-session "$sid" -p Remote --value)" = yes || continue
 test "$(loginctl show-session "$sid" -p Active --value)" = yes || continue
 test "$(loginctl show-session "$sid" -p LockedHint --value)" = no || continue
 printf "%s\n" "$sid"
done`

var sessionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
var mediaDirectory = regexp.MustCompile(`^/[\pL\pN_./-]{1,180}$`)

type desktopIdentity struct{ boot, session string }

func (f *fixtureBoard) mediaSession(ctx context.Context, user string) (desktopIdentity, error) {
	if !accountPattern.MatchString(user) {
		return desktopIdentity{}, problem(409, "尚未配置专用媒体测试账号")
	}
	stdout, e := f.command(ctx, "set -eu; user="+stationshell.Quote(user)+"; "+mediaProbe, "verify-media-desktop")
	if e != nil {
		return desktopIdentity{}, e
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 2 || !bootPattern.MatchString(lines[0]) || !sessionPattern.MatchString(lines[1]) {
		return desktopIdentity{}, problem(409, "专用测试账号尚无已登录、未锁定的远程桌面")
	}
	return desktopIdentity{lines[0], lines[1]}, nil
}

// Every install and verification rechecks the same boot and login session.
// Run archive members under the dedicated account and never overwrite a file.
func (identity desktopIdentity) guard(user string) string {
	return "set -eu; user=" + stationshell.Quote(user) + "; sid=" + stationshell.Quote(identity.session) + "; uid=$(id -u \"$user\"); test \"$(cat /proc/sys/kernel/random/boot_id)\" = " + stationshell.Quote(identity.boot) + `; test "$uid" -ge 1000; test "$(loginctl show-session "$sid" -p Name --value)" = "$user"; test "$(loginctl show-session "$sid" -p Active --value)" = yes; test "$(loginctl show-session "$sid" -p LockedHint --value)" = no; `
}

const mediaDirectoryProbe = `set -eu; home=$(realpath -- "$HOME"); dir=$(realpath -m -- "$(xdg-user-dir MUSIC)/DeckLabReleaseSelftest"); case "$dir" in "$home"/*) ;; *) exit 1 ;; esac; printf "%s\n" "$dir"; `
const mediaInspect = `for name in %NAMES%; do f="$dir/$name"; if [ -L "$f" ]; then printf "%s occupied\n" "$name"; elif [ -f "$f" ] && [ -r "$f" ] && [ -s "$f" ]; then hash=$(sha256sum < "$f"); printf "%s %s\n" "$name" "${hash%% *}"; elif [ -e "$f" ]; then printf "%s occupied\n" "$name"; fi; done; `
const mediaIndex = `f="$dir/release-tone.ogg"; if command -v localsearch >/dev/null && [ ! -L "$f" ] && [ -f "$f" ] && [ -r "$f" ]; then for delay in %DELAYS%; do if info=$(timeout 2 localsearch info "$f" 2>/dev/null) && printf "%s\n" "$info" | grep -q "nie:title: DeckLab Tone 42$"; then printf "indexed\n"; break; fi; [ "$delay" -eq 0 ] || sleep "$delay"; done; fi; `

func mediaInspection(names []string, wait bool) string {
	script := mediaDirectoryProbe
	if slices.Contains(names, "release-tone.ogg") {
		delays := "0"
		if wait {
			// A fresh import may still be queued at seven seconds. Spread the
			// same eight read-only checks across 16 s. Even eight timeouts
			// cost at most 32 s including sleeps, within the 40 s command.
			delays = "1 1 2 2 3 3 4 0"
		}
		script += strings.Replace(mediaIndex, "%DELAYS%", delays, 1)
	}
	// Verify the files after waiting so an earlier digest cannot satisfy a
	// later index observation if the file disappeared or changed.
	return script + strings.Replace(mediaInspect, "%NAMES%", strings.Join(names, " "), 1)
}

func (f *fixtureBoard) inspect(ctx context.Context, user string, identity desktopIdentity, names []string, wait bool) (string, map[string]string, bool, error) {
	script := mediaInspection(names, wait)
	command := identity.guard(user) + `runuser -u "$user" -- env LC_ALL=C.UTF-8 XDG_RUNTIME_DIR="/run/user/$uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" sh -c ` + stationshell.Quote(script)
	stdout, e := f.command(ctx, command, "verify-media-files")
	if e != nil {
		return "", nil, false, e
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if !mediaDirectory.MatchString(lines[0]) || slices.Contains(strings.Split(lines[0], "/"), "..") {
		return "", nil, false, problem(409, "板上媒体目录无效")
	}
	seen := map[string]string{}
	indexed := false
	for _, line := range lines[1:] {
		if line == "indexed" {
			indexed = true
			continue
		}
		name, value, _ := strings.Cut(line, " ")
		if !slices.Contains(names, name) || seen[name] != "" || value != "occupied" && !digestPattern.MatchString(value) {
			return "", nil, false, problem(409, "板上媒体摘要回执无效")
		}
		seen[name] = value
	}
	return lines[0], seen, indexed, nil
}

func pack(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tarball := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		if e := tarball.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); e != nil {
			return nil, e
		}
		if _, e := tarball.Write(data); e != nil {
			return nil, e
		}
	}
	if e := tarball.Close(); e != nil {
		return nil, e
	}
	if e := gz.Close(); e != nil {
		return nil, e
	}
	return buf.Bytes(), nil
}

func (f *fixtureBoard) upload(ctx context.Context, files map[string][]byte) (string, string, error) {
	bundle, e := pack(files)
	if e != nil {
		return "", "", e
	}
	sum, dest := digest(bundle), "/tmp/decklab-visual-"+uid()+".tar.gz"
	create, e := f.backend.request(ctx, "/api/artifact-create", Object{"name": "visual-samples.tar.gz", "size": len(bundle)}, true)
	if e != nil {
		return "", "", e
	}
	id := str(obj(create, "artifact"), "id")
	if id == "" {
		return "", "", problem(503, "暂存媒体样例编号无效")
	}
	started := false
	defer func() {
		if !started {
			_, _ = f.backend.request(ctx, "/api/artifact-delete", Object{"id": id}, true)
		}
	}()
	f.record["upload"] = Object{"artifact_id": id, "sha256": sum, "path": dest, "transport": "UART"}
	if e = f.checkpoint(); e != nil {
		return "", "", e
	}
	for offset := 0; offset < len(bundle); {
		end := min(offset+256*1024, len(bundle))
		if _, e = f.backend.request(ctx, "/api/artifact-append", Object{"id": id, "offset": offset, "data_b64": base64.StdEncoding.EncodeToString(bundle[offset:end])}, true); e != nil {
			return "", "", e
		}
		offset = end
	}
	sealed, e := f.backend.request(ctx, "/api/artifact-seal", Object{"id": id}, true)
	if e != nil {
		return "", "", e
	}
	artifact := obj(sealed, "artifact")
	if artifact["sha256"] != sum || integer(artifact["size"]) != len(bundle) {
		return "", "", problem(409, "暂存媒体样例摘要不匹配")
	}
	started = true
	result, e := f.task(ctx, "upload-media-files", Object{"kind": "file-upload", "artifact_id": id, "path": dest})
	if e != nil {
		return "", "", e
	}
	if result["ok"] != true || result["sha256"] != sum || result["path"] != dest {
		return "", "", problem(409, "板上媒体上传回执未确认")
	}
	return dest, sum, nil
}

const mediaSave = `set -eu; umask 077; dir=$(realpath -m -- "$1"); home=$(realpath -- "$HOME"); case "$dir" in "$home"/*) ;; *) exit 1 ;; esac; mkdir -p -- "$dir"; tmp=$(mktemp -- "$dir/.decklab-media.XXXXXXXX"); trap 'rm -f -- "$tmp"' EXIT; cat > "$tmp"; hash=$(sha256sum < "$tmp"); test "${hash%% *}" = "$3"; ln -T -- "$tmp" "$dir/$2"`

func (f *fixtureBoard) install(ctx context.Context, user string, identity desktopIdentity, directory string, missing map[string][]byte) error {
	path, sum, e := f.upload(ctx, missing)
	if e != nil {
		return e
	}
	var items []string
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		items = append(items, name+":"+digest(missing[name]))
	}
	script := identity.guard(user) + "file=" + stationshell.Quote(path) + `; test -f "$file"; test ! -L "$file"; hash=$(sha256sum < "$file"); test "${hash%% *}" = ` + stationshell.Quote(sum) + `; trap 'rm -f -- "$file"' EXIT; dir=` + stationshell.Quote(directory) + "; save=" + stationshell.Quote(mediaSave) + "; for item in " + strings.Join(items, " ") + `; do name=${item%%:*}; hash=${item#*:}; tar -xOzf "$file" -- "$name" | runuser -u "$user" -- sh -c "$save" _ "$dir" "$name" "$hash"; done`
	_, e = f.command(ctx, script, "install-media-files")
	return e
}

const mediaByteLimit = 1 << 20

func (s *Service) mediaRoot() string {
	root := filepath.Join(s.base, "visual-fixtures")
	if st, e := os.Stat(root); e != nil || !st.IsDir() {
		root = filepath.Join(s.root, "visual-fixtures")
	}
	return root
}

func (s *Service) prepare(ctx context.Context, board *fixtureBoard, user string, required map[string]bool, expectedSession desktopIdentity) (map[string]string, map[string]string, error) {
	paths, issues := map[string]string{}, map[string]string{}
	files, expected := map[string][]byte{}, map[string]string{}
	remaining := int64(mediaByteLimit)
	for _, name := range slices.Sorted(maps.Keys(required)) {
		if !knownSample(name) {
			return nil, nil, problem(400, "无效的媒体样例")
		}
		path := filepath.Join(s.mediaRoot(), name)
		if board.record["desktop_probe"] != nil {
			path = s.desktopFile(name)
			if info, e := os.Lstat(path); e != nil || !info.Mode().IsRegular() || info.Size() > mediaByteLimit {
				return nil, nil, problem(409, "未核对本次桌面测试素材，请检查安装")
			}
		}
		file, e := os.Open(path)
		if errors.Is(e, os.ErrNotExist) {
			issues[name] = "工位尚未安装此项的媒体样例"
			continue
		}
		if e != nil {
			return nil, nil, e
		}
		raw, e := io.ReadAll(io.LimitReader(file, remaining+1))
		file.Close()
		remaining -= int64(len(raw))
		if e != nil || len(raw) == 0 || remaining < 0 {
			return nil, nil, problem(409, "工位媒体样例大小无效")
		}
		files[name], expected[name] = raw, digest(raw)
		if board.record["desktop_probe"] != nil && expected[name] != desktopFixtures[name] {
			return nil, nil, problem(409, "桌面测试素材摘要不匹配，已停止传送")
		}
	}
	if len(files) == 0 {
		return paths, issues, nil
	}
	board.record["expected_sha256"] = expected
	identity, e := board.mediaSession(ctx, user)
	if e != nil {
		return nil, nil, e
	}
	if expectedSession.session != "" && expectedSession != identity {
		return nil, nil, problem(409, "媒体用例的会话与本轮登录的桌面不一致")
	}
	board.record["boot_id"], board.record["session"] = identity.boot, identity.session
	names := slices.Sorted(maps.Keys(files))
	directory, existing, indexed, e := board.inspect(ctx, user, identity, names, false)
	if e != nil {
		return nil, nil, e
	}
	missing := map[string][]byte{}
	for name, data := range files {
		if existing[name] == "" {
			missing[name] = data
		}
	}
	if len(missing) > 0 {
		if e = board.install(ctx, user, identity, directory, missing); e != nil {
			return nil, nil, e
		}
	}
	const tone = "release-tone.ogg"
	wait := missing[tone] != nil || files[tone] != nil && existing[tone] == expected[tone] && !indexed
	if len(missing) > 0 || wait {
		original := directory
		directory, existing, indexed, e = board.inspect(ctx, user, identity, names, wait)
		if e != nil {
			return nil, nil, e
		}
		if directory != original {
			return nil, nil, problem(409, "媒体目录已变化，请核对专用账号与原文件")
		}
	}
	board.record["directory"], board.record["observed_sha256"], board.record["music_indexed"] = directory, existing, indexed
	for name, value := range expected {
		switch {
		case existing[name] != value:
			issues[name] = "同名媒体文件已存在或摘要不匹配，请核对原文件"
		case name == tone && !indexed:
			issues[name] = "GNOME 音乐尚未索引测试音轨"
		default:
			paths[name] = directory + "/" + name
		}
	}
	return paths, issues, nil
}
