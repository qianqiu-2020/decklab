//go:build decklab_registry_slice

package stationagent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/strictjson"
)

const modelLimit = 16 << 20

func modelTransport() (*http.Transport, error) {
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 20 * time.Second, TLSHandshakeTimeout: 20 * time.Second, DisableKeepAlives: true}
	if v := os.Getenv("DECKLAB_DEVICE_AGENT_HTTPS_PROXY"); v != "" {
		u, e := url.Parse(v)
		invalid := modelError("proxy-config", "模型代理需使用回环地址和有效端口")
		if e != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || badURLChars.MatchString(v) {
			return nil, invalid
		}
		if n, e := strconv.Atoi(u.Port()); e != nil || n <= 0 || n > 65535 {
			return nil, invalid
		}
		tr.Proxy = http.ProxyURL(u)
	}
	return tr, nil
}
func (m *Model) Request(ctx context.Context, body Object) (Object, error) {
	return m.request(ctx, body, nil)
}
func (m *Model) request(ctx context.Context, body Object, output func(string) error) (Object, error) {
	tr, e := modelTransport()
	if e != nil {
		return nil, e
	}
	if m.transport != nil {
		tr = m.transport.Clone()
	}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	if body["model"] != m.Name || yes(body["stream"]) || m.key == "" || endpoint(m.endpoint) != m.endpoint {
		return nil, fail(502, "模型请求无效")
	}
	stream := output != nil
	for {
		data := maps.Clone(body)
		if stream {
			data["stream"] = true
		} else if output != nil {
			data["stream"] = false
		}
		raw, e := json.Marshal(data)
		if e != nil || len(raw) > modelLimit {
			return nil, fail(502, "模型请求超出大小限制")
		}
		req, e := http.NewRequestWithContext(ctx, "POST", m.endpoint, bytes.NewReader(raw))
		if e != nil {
			return nil, fail(502, "模型请求无效")
		}
		req.Header.Set("Authorization", "Bearer "+m.key)
		req.Header.Set("Content-Type", "application/json")
		// RoundTrip never follows redirects, so an endpoint cannot send the key to a new origin.
		res, e := tr.RoundTrip(req)
		if e != nil {
			return nil, connectionError(e)
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			var detail string
			if stream && (res.StatusCode == 400 || res.StatusCode == 422) {
				buf, _ := io.ReadAll(io.LimitReader(res.Body, 8192))
				detail = strings.ToLower(string(buf))
			}
			res.Body.Close()
			if strings.Contains(detail, "stream") && (strings.Contains(detail, "unsupported") || strings.Contains(detail, "not supported")) {
				stream = false
				continue
			}
			return nil, httpError(res.StatusCode)
		}
		defer res.Body.Close()
		content, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if stream && content == "text/event-stream" {
			return readStream(res.Body, m.Name, output)
		}
		b, e := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
		if e != nil {
			return nil, connectionError(e)
		}
		if len(b) > 1<<20 {
			return nil, modelError("invalid-response", "请求结果超出大小限制")
		}
		v, e := strictjson.Decode(b)
		if e != nil || obj(v) == nil {
			return nil, modelError("invalid-response", "模型服务返回了无效的响应")
		}
		return obj(v), nil
	}
}
func connectionError(e error) *Error {
	var timeout net.Error
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var tlsErr tls.RecordHeaderError
	switch {
	case errors.As(e, &timeout) && timeout.Timeout():
		return modelError("timeout", "模型服务连接或响应超时")
	case errors.As(e, &dns):
		return modelError("dns", "无法解析模型服务域名")
	case errors.As(e, &cert) || errors.As(e, &tlsErr) || strings.Contains(e.Error(), "tls:"):
		return modelError("tls", "模型服务 TLS 握手失败")
	default:
		return modelError("connection", "无法连接模型服务")
	}
}

type streamCall struct{ id, name, args strings.Builder }

func readStream(reader io.Reader, model string, output func(string) error) (Object, error) {
	r := &io.LimitedReader{R: reader, N: modelLimit + 1}
	scan := bufio.NewReader(r)
	packet := bytes.Buffer{}
	meta := Object{"object": "chat.completion", "model": model}
	message := Object{"role": "assistant", "content": nil}
	calls := map[int]*streamCall{}
	texts := map[string]*strings.Builder{"content": {}, "reasoning_content": {}, "refusal": {}}
	finish := ""
	invalid := modelError("invalid-response", "模型流式响应未完成")
	for {
		line, e := scan.ReadBytes('\n')
		if r.N == 0 {
			return nil, modelError("invalid-response", "模型流式响应超出大小限制")
		}
		if e != nil && e != io.EOF {
			return nil, connectionError(e)
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			packet.Write(bytes.TrimSpace(line[5:]))
		}
		if e == nil && len(bytes.TrimSpace(line)) != 0 {
			continue
		}
		if packet.Len() == 0 {
			if e == io.EOF {
				break
			}
			continue
		}
		if packet.String() == "[DONE]" {
			break
		}
		v, err := strictjson.Decode(packet.Bytes())
		packet.Reset()
		p := obj(v)
		if _, bad := p["error"]; err != nil || bad || p == nil {
			return nil, invalid
		}
		for _, k := range []string{"id", "created", "model", "usage"} {
			if p[k] != nil {
				meta[k] = p[k]
			}
		}
		for _, choice := range objects(p["choices"]) {
			if choice == nil {
				return nil, invalid
			}
			if number(choice["index"]) != 0 {
				continue
			}
			finish = first(choice["finish_reason"], finish)
			delta := obj(choice["delta"])
			for k, b := range texts {
				if part := str(delta[k]); part != "" {
					b.WriteString(part)
					if k == "content" && output != nil {
						if err = output(b.String()); err != nil {
							return nil, err
						}
					}
				}
			}
			for _, part := range objects(delta["tool_calls"]) {
				idx, ok := integer(part["index"])
				if !ok || idx < 0 || idx >= 64 {
					return nil, modelError("invalid-response", "模型返回了无效的工具调用")
				}
				c := calls[idx]
				if c == nil {
					c = &streamCall{}
					calls[idx] = c
				}
				c.id.WriteString(str(part["id"]))
				f := obj(part["function"])
				c.name.WriteString(str(f["name"]))
				c.args.WriteString(str(f["arguments"]))
			}
		}
		if e == io.EOF {
			break
		}
	}
	if finish == "" {
		return nil, modelError("invalid-response", "模型流式响应提前断开")
	}
	for k, b := range texts {
		if b.Len() != 0 {
			message[k] = b.String()
		}
	}
	if len(calls) > 0 {
		out := []Object{}
		for _, i := range slices.Sorted(maps.Keys(calls)) {
			c := calls[i]
			out = append(out, Object{"id": c.id.String(), "type": "function", "function": Object{"name": c.name.String(), "arguments": c.args.String()}})
		}
		message["tool_calls"] = out
	}
	meta["choices"] = []Object{{"index": 0, "message": message, "finish_reason": finish}}
	return meta, nil
}
