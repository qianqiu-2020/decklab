//go:build decklab_registry_slice

// Package stationtransfer shares one staging and publication protocol across
// low-level requests, file jobs and serial command input.
package stationtransfer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

const (
	Chunk = 10240
	Batch = 3 * Chunk
	Block = 1 << 20
	Idle  = 10 * time.Minute
)

// The collector binds each invocation to the original device, connection,
// lease and task. Binary channels additionally provide a byte stream.
type Link struct {
	Eval func(context.Context, string, time.Duration) (string, error)
	Pipe func(context.Context, string, io.Reader, io.Writer) error
	// Optional upload cap for paced links. Never enlarge a negotiated batch.
	MaxBatch int
}
type Transfer struct {
	link                                     Link
	ID, Direction, Path, SHA256              string
	Offset, Size                             int64
	ChunkSize, BatchSize                     int
	Gzip                                     bool
	compress, overwrite, failed, finished    bool
	target, parent, dir, file, proof, cookie string
	digest                                   hash.Hash
	binary                                   *stream
	serial                                   serialTools
}

func newID() string { var b [12]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func fail(status int, detail string) error {
	return &stationtask.QueueFailure{Status: status, Detail: detail}
}
func uncertain(e error) bool {
	var f *stationtask.QueueFailure
	return e == nil || errors.As(e, &f) && f.Status == 502
}

func ValidPath(path string) bool {
	return len(path) <= 1024 && strings.HasPrefix(path, "/") && utf8.ValidString(path) && !strings.ContainsFunc(path, func(ch rune) bool { return ch < 32 || ch == 127 })
}
func field(output, key string) string {
	var result string
	for line := range strings.SplitSeq(output, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), key+"="); ok {
			result = value
		}
	}
	return result
}
func peerError(reply string) string {
	switch field(reply, "SD_ERROR") {
	case "exists":
		return "目标已存在 (exists)"
	case "create":
		return "无法创建暂存文件 (create)"
	case "unreadable":
		return "文件不可读 (unreadable)"
	case "stage":
		return "暂存文件不可用 (stage)"
	case "promote":
		return "无法发布目标文件 (promote)"
	case "checksum":
		return "内容校验失败 (checksum)"
	}
	return "未确认"
}

var sha = regexp.MustCompile("^[a-f0-9]{64}$")

func stats(name string) string {
	return `size=$(wc -c < ` + name + `) && checksum=$(sha256sum < ` + name + `) && printf 'SD_SIZE=%s\nSD_SHA=%s\n' "$size" "${checksum%% *}"`
}
func fingerprint(value string) (int64, string, bool) {
	raw, digest := field(value, "SD_SIZE"), field(value, "SD_SHA")
	size, e := strconv.ParseUint(raw, 10, 63)
	return int64(size), digest, e == nil && len(raw) <= 19 && sha.MatchString(digest)
}
func (t *Transfer) conflict() string {
	p := t.target
	if t.overwrite {
		return "[ -d " + p + " ] || { [ ! -L " + p + " ] && [ -e " + p + " ] && [ ! -f " + p + " ]; }"
	}
	return "[ -e " + p + " ] || [ -L " + p + " ]"
}
func (t *Transfer) owns() string {
	// One 24-byte nonce and a newline. Check length before reading, including
	// for cleanup, so a truncated or extended marker never grants ownership.
	return "[ -d " + t.dir + " ] && [ ! -L " + t.dir + " ] && [ -f " + t.proof + " ] && [ ! -L " + t.proof +
		` ] && [ "$(wc -c < ` + t.proof + `)" = 25 ] && (IFS= read -r owner < ` + t.proof + ` && [ "$owner" = ` + t.cookie + " ])"
}

func Start(ctx context.Context, link Link, direction, path string, size int64, overwrite bool) (*Transfer, error) {
	if !ValidPath(path) {
		return nil, fail(400, "板端路径必须是长度不超过 1024 字节的绝对路径，不能包含控制字符")
	}
	if direction != "upload" && direction != "download" {
		return nil, fail(400, "direction 必须是 upload 或 download")
	}
	if link.Eval == nil {
		return nil, fail(503, "传输通路不可用")
	}
	q := stationshell.Quote
	t := &Transfer{link: link, ID: newID(), Path: path, Direction: direction, Size: size, overwrite: overwrite, digest: sha256.New(), target: q(path), ChunkSize: Chunk, BatchSize: Batch}
	if link.Pipe != nil {
		t.ChunkSize, t.BatchSize = Block, Block
	}
	if direction == "download" {
		info := stats(t.target)
		if link.Pipe == nil {
			info = `if [ "$sd_hash" = board ]; then ` + info + `; else size=$(wc -c < ` + t.target + `) && echo SD_SIZE="$size"; fi`
		}
		command := "if [ -f " + t.target + " ] && [ -r " + t.target + " ]; then " + info + "; else echo SD_ERROR=unreadable; fi"
		out, e := t.prepare(ctx, command, 300*time.Second)
		if e != nil {
			return nil, e
		}
		var valid bool
		t.Size, t.SHA256, valid = fingerprint(out)
		if t.serial.hostHash {
			t.Size, e = strconv.ParseInt(field(out, "SD_SIZE"), 10, 64)
			valid = e == nil && t.Size >= 0
		}
		if !valid {
			return nil, fail(409, "板端文件不可读或无法核实校验值")
		}
		if t.serial.hostHash {
			t.SHA256, e = t.readback(ctx, t.target, "", t.Size)
			if e != nil {
				return nil, e
			}
		}
		return t, nil
	}
	if size < 0 {
		return nil, fail(400, "上传文件大小无效")
	}
	cmd, err := t.stageCommand()
	if err != nil {
		return nil, err
	}
	out, e := t.prepare(ctx, cmd, 45*time.Second)
	if link.MaxBatch > 0 {
		t.BatchSize = min(t.BatchSize, link.MaxBatch)
	}
	if e != nil || field(out, "SD_OK") != "1" {
		if e != nil && field(out, "SD_MISSING") != "" {
			// The probe exited before mkdir. There is no stage to clean up.
			return nil, e
		}
		if e == nil {
			e = fail(409, "无法准备板端上传目录："+peerError(out))
			if field(out, "SD_ERROR") == "exists" {
				return nil, e
			}
		}
		// Preserve the candidate for checked cleanup if the acknowledgement was lost.
		t.failed = true
		return t, e
	}
	return t, nil
}

func (t *Transfer) stageCommand() (string, error) {
	q := stationshell.Quote
	split := strings.LastIndex(t.Path, "/") + 1
	parent, name := t.Path[:split], t.Path[split:]
	if name == "" || name == "." || name == ".." {
		return "", fail(409, "板端目标必须是文件")
	}
	dir := parent + ".decklab-" + t.ID + ".part"
	proof := ".owner"
	if name == proof {
		proof = ".owner-proof"
	}
	t.parent, t.dir, t.file, t.proof, t.cookie = q(parent), q(dir), q(dir+"/"+name), q(dir+"/"+proof), newID()
	return "umask 077; if " + t.conflict() + "; then echo SD_ERROR=exists; elif mkdir -- " + t.dir + `; then if (set -C; printf '%s\n' ` + t.cookie + " > " + t.proof + " && : > " + t.file + "); then echo SD_OK=1; else echo SD_ERROR=create; fi; else echo SD_ERROR=create; fi", nil
}

func (t *Transfer) active(direction string, offset int64) error {
	if t.failed || t.finished || direction != t.Direction {
		return fail(409, "文件传输已结束")
	}
	if offset != t.Offset || offset < 0 || offset >= t.Size {
		return fail(409, "分块偏移不匹配")
	}
	return nil
}
func (t *Transfer) verify(ctx context.Context, name, guard string, size int64, want string) bool {
	if ctx.Err() != nil {
		return false
	}
	if t.serial.hostHash {
		got, e := t.readback(ctx, name, guard, size)
		return e == nil && got == want
	}
	command := stats(name)
	if guard != "" {
		command = "if " + guard + "; then " + command + "; fi"
	}
	out, e := t.link.Eval(ctx, command, 120*time.Second)
	total, digest, ok := fingerprint(out)
	return e == nil && ok && size == total && digest == want
}
func (t *Transfer) Write(ctx context.Context, offset int64, data []byte, batch bool) error {
	if e := t.active("upload", offset); e != nil {
		return e
	}
	limit := t.ChunkSize
	if batch {
		limit = t.BatchSize
	}
	if len(data) == 0 || len(data) > limit || int64(len(data)) > t.Size-offset {
		return fail(400, "上传分块长度不匹配")
	}
	if t.link.Pipe != nil {
		if e := t.send(ctx, data); e != nil {
			t.failed = true
			return e
		}
		t.digest.Write(data)
	} else if e := t.sendSerial(ctx, data, batch); e != nil {
		return e
	}
	t.Offset += int64(len(data))
	return nil
}
func (t *Transfer) Read(ctx context.Context, offset int64) ([]byte, error) {
	if e := t.active("download", offset); e != nil {
		return nil, e
	}
	n := int(min(int64(t.ChunkSize), t.Size-offset))
	var data []byte
	var e error
	if t.link.Pipe != nil {
		data, e = t.receive(ctx, n)
	} else {
		data, e = t.receiveSerial(ctx, n)
	}
	if e != nil {
		t.failed = true
		return nil, e
	}
	t.digest.Write(data)
	t.Offset += int64(len(data))
	return data, nil
}
func (t *Transfer) Finish(ctx context.Context, expected string) error {
	if t.finished || t.failed || t.Offset != t.Size {
		return fail(409, "文件尚未完整传输")
	}
	t.failed = true
	if e := t.endStream(false); e != nil {
		return e
	}
	digest := hex.EncodeToString(t.digest.Sum(nil))
	if expected != "" && expected != digest {
		return fail(502, "传输内容的 SHA-256 校验失败")
	}
	if t.Direction == "download" {
		if t.SHA256 != digest || !t.verify(ctx, t.target, "", t.Size, digest) {
			return fail(409, "板端文件在传输期间发生变化")
		}
	} else if e := t.publish(ctx, digest); e != nil {
		return e
	}
	t.finished, t.failed, t.SHA256 = true, false, digest
	return nil
}

func (t *Transfer) publishCommand(check string) string {
	tmp := t.file
	move := "ln -Tn -- " + tmp + " " + t.target + " && rm -f -- " + tmp
	if t.overwrite {
		move = "mv -f -- " + tmp + " " + t.parent
	}
	return "if ! { " + t.staged() + "; }; then echo SD_ERROR=stage; elif " + t.conflict() + "; then echo SD_ERROR=exists; elif " + check + "; then if " + move + "; then rm -f -- " + t.proof + "; rmdir -- " + t.dir + " 2>/dev/null; echo SD_OK=1; else echo SD_ERROR=promote; fi; else echo SD_ERROR=checksum; fi"
}

func (t *Transfer) publish(ctx context.Context, digest string) error {
	tmp := t.file
	size := strconv.FormatInt(t.Size, 10)
	check := stats(tmp) + ` && [ "$size" = ` + size + ` ] && [ "${checksum%% *}" = ` + digest + " ]"
	if t.serial.hostHash {
		got, err := t.readback(ctx, tmp, t.staged(), t.Size)
		if err != nil {
			return err
		}
		if got != digest {
			return fail(502, "板端暂存文件回读校验失败，未发布目标文件")
		}
		check = `[ "$(wc -c < ` + tmp + `)" = ` + size + " ]"
	}
	command := t.publishCommand(check)
	out, e := t.link.Eval(ctx, command, 300*time.Second)
	if e != nil && !uncertain(e) {
		return e
	}
	if e != nil || field(out, "SD_OK") != "1" {
		// Read back one time. Never replay an append or rename.
		if field(out, "SD_ERROR") != "" || !t.verify(ctx, t.target, "[ ! -e "+tmp+" ] && [ ! -L "+tmp+" ] && [ -f "+t.target+" ] && [ ! -L "+t.target+" ]", t.Size, digest) {
			return fail(502, "板端校验或落盘失败："+peerError(out))
		}
	}
	return nil
}

func (t *Transfer) staged() string {
	return t.owns() + " && [ -f " + t.file + " ] && [ ! -L " + t.file + " ]"
}

// Stop abandons a transport locally without touching a replacement board.
func (t *Transfer) Stop() { _ = t.endStream(true); t.failed = true }
func (t *Transfer) Abort(ctx context.Context) error {
	t.Stop()
	if t.Direction != "upload" || t.finished {
		return nil
	}
	cmd := "if " + t.owns() + "; then rm -f -- " + t.file + " " + t.proof + " && rmdir -- " + t.dir + " && echo SD_OK=1; elif [ ! -e " + t.dir + " ] && [ ! -L " + t.dir + " ]; then echo SD_OK=1; fi"
	out, e := t.link.Eval(ctx, cmd, 10*time.Second)
	if e != nil {
		return e
	}
	if field(out, "SD_OK") != "1" {
		return fail(502, "暂存文件清理未确认")
	}
	return nil
}
