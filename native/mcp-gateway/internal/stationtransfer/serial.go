//go:build decklab_registry_slice

package stationtransfer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"io"
	"strconv"
	"strings"
	"time"
)

func compressed(data []byte) []byte {
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	z.Write(data)
	z.Close()
	if buf.Len()*5 <= len(data)*4 {
		return buf.Bytes()
	}
	return nil
}

// POSIX printf %b accepts \0ooo for each byte. The format is fixed, and no
// file byte (including quotes, NUL and line endings) becomes shell syntax.
func octalBytes(data []byte) string {
	var out strings.Builder
	out.Grow(5 * len(data))
	for _, b := range data {
		out.WriteString(`\0`)
		out.WriteByte('0' + b>>6)
		out.WriteByte('0' + (b>>3)&7)
		out.WriteByte('0' + b&7)
	}
	return out.String()
}

func (t *Transfer) sendSerial(ctx context.Context, data []byte, batch bool) error {
	body, decompress := data, ""
	if t.Gzip {
		if small := compressed(data); small != nil {
			body = small
			decompress = " | gzip -d"
		}
	}
	var write string
	if t.serial.octal {
		write = "printf '%b' '" + octalBytes(body) + "'"
	} else {
		write = "printf %s '" + base64.StdEncoding.EncodeToString(body) + "' | base64 -d"
	}
	if !batch && len(write)+2*len(t.file)+230 > 4095 {
		return fail(413, "分块编码后超过串口终端行长，请缩小分块")
	}
	// Frame splits the script into short, quoted lines before writing it.
	tmp := t.file
	cmd := "if " + t.staged() + ` && [ "$(wc -c < ` + tmp + `)" = ` + strconv.FormatInt(t.Offset, 10) + " ]; then " + write + decompress + " >> " + tmp + `; r=$?; s=$(wc -c < ` + tmp + `); printf 'SD_RC=%s\nSD_SIZE=%s\n' "$r" "$s"; else echo SD_ERROR=stage; fi`
	out, e := t.link.Eval(ctx, cmd, 120*time.Second)
	if e != nil && !uncertain(e) {
		t.failed = true
		return e
	}
	end := t.Offset + int64(len(data))
	t.digest.Write(data)
	if e == nil && field(out, "SD_RC") == "0" && field(out, "SD_SIZE") == strconv.FormatInt(end, 10) {
		return nil
	}
	if field(out, "SD_ERROR") == "" && t.verify(ctx, tmp, t.staged(), end, hex.EncodeToString(t.digest.Sum(nil))) {
		return nil
	}
	t.failed = true
	if field(out, "SD_ERROR") == "stage" {
		return fail(409, "板端暂存文件或写入位置已变化，已停止传输")
	}
	return fail(502, "板端写入结果不确定，校验未通过")
}

func (t *Transfer) receiveSerial(ctx context.Context, n int) ([]byte, error) {
	data, err := t.readBlock(ctx, t.target, "", t.Offset, n, t.compress)
	if err == nil && t.Gzip {
		t.compress = compressed(data) != nil
	}
	return data, err
}

func decodeSerial(value string, n int, compress bool) ([]byte, error) {
	if len(value) > 2*Chunk || strings.ContainsAny(value, "\r\n") {
		return nil, fail(502, "板端返回的分块损坏")
	}
	raw, e := base64.StdEncoding.DecodeString(value)
	if e != nil {
		return nil, fail(502, "板端返回的分块损坏")
	}
	if compress {
		src := bytes.NewReader(raw)
		z, e := gzip.NewReader(src)
		if e != nil {
			return nil, fail(502, "板端返回的 gzip 分块损坏")
		}
		z.Multistream(false)
		data, e := io.ReadAll(io.LimitReader(z, Chunk+1))
		if z.Close() != nil || e != nil || len(data) > Chunk || src.Len() != 0 {
			return nil, fail(502, "板端返回的 gzip 分块损坏")
		}
		raw = data
	}
	if len(raw) != n {
		return nil, fail(409, "板端文件已变化，分块长度不匹配")
	}
	return raw, nil
}
