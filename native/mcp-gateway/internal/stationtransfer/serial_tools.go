//go:build decklab_registry_slice

package stationtransfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

// Tools vary even between two builds of the same BusyBox release. Keep the
// selection local to this transfer. A reconnect must negotiate from scratch.
type serialTools struct {
	octal, hostHash bool
	reader          string
}

// The C locale makes read -n and printf operate on bytes. An empty field
// terminated by a zero byte represents NUL. Never store the raw file in a shell
// variable or send binary data unframed to the terminal.
const shellHex = `while [ "$left" -gt 0 ] && IFS= read -r -n 1 -d '' b; do
  left=$((left-1))
  if [ -z "$b" ]; then printf 00; else printf '%02x' "'$b"; fi
done`

// Run these tests inside the original start frame, before creating any
// files. Exercise the options we actually use, not just the command name.
const serialProbe = `(
export LC_ALL=C
need() { echo "SD_MISSING=$1"; exit 0; }
[ "$(printf x | wc -c)" = 1 ] || need wc
sd_hash=host
case "$(sha256sum </dev/null)" in e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855*) sd_hash=board;; esac
sd_read=none
sd_write=none
sd_gzip=0
`

// The octal string is a complete gzip member containing a single 'X'.
// Some images provide gzip but omit the decompressor.
const probeUpload = `for u in mkdir rm rmdir; do command -v "$u" >/dev/null || need staging; done
if [ "$(printf YWJj | base64 -d 2>/dev/null)" = abc ]; then sd_write=base64
elif [ "$(printf '%b' '\0101\0102')" = AB ]; then sd_write=octal
else need decode; fi
if command -v gzip >/dev/null 2>&1 && [ "$(printf '%b' '\0037\0213\0010\0000\0000\0000\0000\0000\0002\0377\0213\0000\0000\0113\0066\0262\0267\0001\0000\0000\0000' | gzip -d 2>/dev/null)" = X ]; then sd_gzip=1; fi
`

const probeReader = `sample() { printf '\101\000\377'; }
if [ "$(sample | dd bs=3 count=1 2>/dev/null | base64 | tr -d '\r\n')" = QQD/ ]; then sd_read=base64
elif [ "$(sample | od -An -v -tx1 -j 1 -N 2 | tr -d ' \n')" = 00ff ]; then sd_read=od
elif [ "$(sample | hexdump -v -s 0 -n 3 -e '1/1 "%02x"')" = 4100ff ]; then sd_read=hex
elif [ "$(sample | ( left=3; ` + shellHex + `
))" = 4100ff ]; then
  sd_read=ash
  if [ "$(printf x | dd bs=1 count=1 2>/dev/null)" = x ]; then sd_read=ash-dd; fi
else need readback; fi
`

func missingTool(name string) string {
	switch name {
	case "wc":
		return "板端缺少可用的 wc -c，无法核对文件大小"
	case "staging":
		return "板端需要 mkdir、rm 和 rmdir 管理临时文件"
	case "ln":
		return "板端缺少 ln，无法保证不覆盖已有文件"
	case "mv":
		return "板端缺少 mv，无法替换目标文件"
	case "decode":
		return "板端不支持 base64 -d 或 printf %b，无法解码串口数据"
	case "readback":
		return "板端无法回读文件，请提供 base64、od、hexdump 或支持逐字节读取的 ash"
	default:
		return "串口传输工具检测回执不完整"
	}
}

func (t *Transfer) prepare(ctx context.Context, command string, timeout time.Duration) (string, error) {
	if t.link.Pipe != nil {
		return t.link.Eval(ctx, command, timeout)
	}
	probe := serialProbe
	if t.Direction == "upload" {
		move := "ln"
		if t.overwrite {
			move = "mv"
		}
		probe += "command -v " + move + " >/dev/null || need " + move + "\n" + probeUpload +
			"if [ \"$sd_hash\" = host ]; then\n" + probeReader + "fi\n"
	} else {
		probe += probeReader + `if [ "$sd_read" = base64 ] && gzip -c </dev/null >/dev/null; then sd_gzip=1; fi
`
	}
	probe += `printf 'SD_WRITE=%s\nSD_READ=%s\nSD_HASH=%s\nSD_GZIP=%s\n' "$sd_write" "$sd_read" "$sd_hash" "$sd_gzip"
`
	out, err := t.link.Eval(ctx, probe+command+"\n) 2>/dev/null", timeout)
	if err != nil {
		return "", err
	}
	if name := field(out, "SD_MISSING"); name != "" {
		return out, fail(409, missingTool(name))
	}
	if field(out, "SD_ERROR") != "" {
		return out, nil
	}
	reader, writer, hash := field(out, "SD_READ"), field(out, "SD_WRITE"), field(out, "SD_HASH")
	if hash != "board" && hash != "host" ||
		t.Direction == "upload" && writer != "base64" && writer != "octal" ||
		(t.Direction == "download" || hash == "host") && reader != "base64" && reader != "od" && reader != "hex" && reader != "ash" && reader != "ash-dd" {
		return "", fail(502, "串口传输工具检测回执不完整")
	}
	t.serial = serialTools{octal: writer == "octal", hostHash: hash == "host", reader: reader}
	if t.serial.octal {
		// Five input characters per byte, even for incompressible files.
		t.ChunkSize, t.BatchSize = 512, 2048
	}
	t.Gzip = field(out, "SD_GZIP") == "1"
	return out, nil
}

// Read one bounded block. Both the fast download path and digest fallback
// use the same guarded link and private response window as an upload.
func (t *Transfer) readBlock(ctx context.Context, file, guard string, offset int64, n int, compress bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if guard != "" {
		guard += " && "
	}
	dd := fmt.Sprintf("dd if=%s bs=%d skip=%d count=1 2>/dev/null", file, Chunk, offset/Chunk)
	var encode string
	switch t.serial.reader {
	case "base64":
		encode = dd
		if compress {
			encode += " | gzip -c"
		}
		encode += ` | base64 | tr -d '\r\n'`
	case "od":
		encode = fmt.Sprintf(`od -An -v -tx1 -j %d -N %d < %s | tr -d ' \n'`, offset, n, file)
	case "hex":
		encode = fmt.Sprintf(`hexdump -v -s %d -n %d -e '1/1 "%%02x"' < %s`, offset, n, file)
	case "ash-dd":
		encode = dd + " | (export LC_ALL=C; left=" + strconv.Itoa(n) + "; " + shellHex + "\n)"
	case "ash":
		// Tiny initramfs builds may even omit dd. Limit this read to exactly
		// the requested extent, including when the source grows concurrently.
		encode = fmt.Sprintf(`(export LC_ALL=C; i=0; left=%d
while [ "$i" -lt %d ] && IFS= read -r -n 1 -d '' b; do i=$((i+1)); done
`, n, offset) + shellHex + `; ) < ` + file
	default:
		return nil, fail(502, "串口传输工具检测回执不完整")
	}
	// A leading subshell must not turn command substitution into $((...)).
	cmd := "if " + guard + "[ -f " + file + " ] && [ -r " + file + " ]; then d=$( " + encode + ` ); printf 'SD_DATA=%s\n' "$d"; else echo SD_ERROR=missing; fi`
	out, err := t.link.Eval(ctx, cmd, 45*time.Second)
	if err != nil {
		return nil, err
	}
	value := field(out, "SD_DATA")
	if field(out, "SD_ERROR") != "" || len(value) > 2*Chunk {
		return nil, fail(502, "板端文件回读失败，请核对文件和串口连接")
	}
	if t.serial.reader == "base64" {
		return decodeSerial(value, n, compress)
	}
	data, err := hex.DecodeString(value)
	if err != nil || len(data) != n {
		return nil, fail(502, "板端文件回读失败，请核对文件和串口连接")
	}
	return data, nil
}

func (t *Transfer) readback(ctx context.Context, file, guard string, size int64) (string, error) {
	h := sha256.New()
	for off := int64(0); off < size; {
		data, err := t.readBlock(ctx, file, guard, off, int(min(int64(Chunk), size-off)), false)
		if err != nil {
			return "", err
		}
		h.Write(data)
		off += int64(len(data))
	}
	if guard != "" {
		guard += " && "
	}
	cmd := "if " + guard + "[ -f " + file + " ] && [ -r " + file + " ]; then size=$(wc -c < " + file + `) && echo SD_SIZE="$size"; fi`
	if err := ctx.Err(); err != nil {
		return "", err
	}
	out, err := t.link.Eval(ctx, cmd, 45*time.Second)
	if err != nil {
		return "", err
	}
	if field(out, "SD_SIZE") != strconv.FormatInt(size, 10) {
		return "", fail(409, "板端文件在传输期间发生变化")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
