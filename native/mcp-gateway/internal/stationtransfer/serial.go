//go:build decklab_registry_slice

package stationtransfer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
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
func (t *Transfer) sendSerial(ctx context.Context, data []byte, batch bool) error {
	body, decode := data, "base64 -d"
	if t.Gzip {
		if small := compressed(data); small != nil {
			body = small
			decode += " | gzip -d"
		}
	}
	encoded := base64.StdEncoding.EncodeToString(body)
	if !batch && len(encoded)+2*len(t.file)+230 > 4095 {
		return fail(413, "分块编码后超过串口终端行长，请缩小分块")
	}
	// Frame splits the script into short, quoted lines before writing it.
	tmp := t.file
	cmd := "if " + t.owns() + " && [ -f " + tmp + " ] && [ ! -L " + tmp + ` ] && [ "$(wc -c < ` + tmp + `)" = ` + strconv.FormatInt(t.Offset, 10) + " ]; then printf %s '" + encoded + "' | " + decode + " >> " + tmp + `; r=$?; s=$(wc -c < ` + tmp + `); printf 'SD_RC=%s\nSD_SIZE=%s\n' "$r" "$s"; else echo SD_ERROR=stage; fi`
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
	if field(out, "SD_ERROR") == "" && t.verify(ctx, "if "+t.owns()+" && [ -f "+tmp+" ] && [ ! -L "+tmp+" ]; then "+stats(tmp)+"; fi", end, hex.EncodeToString(t.digest.Sum(nil))) {
		return nil
	}
	t.failed = true
	return fail(502, "板端写入结果不确定，校验未通过")
}

func (t *Transfer) receiveSerial(ctx context.Context, n int) ([]byte, error) {
	encode := "base64"
	if t.compress {
		encode = "gzip -c | base64"
	}
	cmd := "if [ -f " + t.target + " ]; then d=$(dd if=" + t.target + fmt.Sprintf(" bs=%d skip=%d count=1 2>/dev/null | ", Chunk, t.Offset/Chunk) + encode + ` | tr -d "\r\n"); printf 'SD_DATA=%s\n' "$d"; else echo SD_ERROR=missing; fi`
	out, e := t.link.Eval(ctx, cmd, 45*time.Second)
	if e != nil {
		return nil, e
	}
	value := field(out, "SD_DATA")
	if len(value) > 2*Chunk || strings.ContainsAny(value, "\r\n") {
		return nil, fail(502, "板端返回的分块损坏")
	}
	raw, e := base64.StdEncoding.DecodeString(value)
	if e != nil {
		return nil, fail(502, "板端返回的分块损坏")
	}
	if t.compress {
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
	if t.Gzip {
		t.compress = compressed(raw) != nil
	}
	return raw, nil
}
