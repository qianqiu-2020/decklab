package stationimage

import (
	"bytes"
	"encoding/binary"
	"strings"
	"unicode/utf8"
)

type property struct {
	node, name string
	raw        []byte
}
type fitFile struct {
	data      []byte
	total     int
	props     []property
	remaining int64
}
type payload struct {
	name string
	data []byte
}

func be(b []byte, i int) int { return int(binary.BigEndian.Uint32(b[i:])) }
func nameOK(s []byte) bool {
	for _, c := range s {
		if c < 32 || c > 126 || c == '/' {
			return false
		}
	}
	return true
}
func fitText(raw []byte) string {
	if len(raw) > 161 {
		return ""
	}
	v := bytes.TrimRight(raw, "\x00")
	if !utf8.Valid(v) || len(v) > 160 || bytes.IndexFunc(v, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return ""
	}
	return string(v)
}
func (p property) image() bool {
	return strings.HasPrefix(p.node, "/images/") && strings.Count(p.node, "/") == 2
}
func parseFIT(data []byte) (*fitFile, error) {
	return parseFDT(data, nil)
}

// FIT and the board description both use the FDT wire format. A prepared
// boot tree also needs every empty node and the original property offsets.
func parseFDT(data []byte, tree *BootTree) (*fitFile, error) {
	if len(data) < 40 || be(data, 0) != 0xd00dfeed || be(data, 20) != 17 || be(data, 24) > 17 {
		return nil, errImage
	}
	total, start, names, ns, sz := be(data, 4), be(data, 8), be(data, 12), be(data, 32), be(data, 36)
	if total < 40 || total > len(data) || start < 40 || start%4 != 0 || names < 40 || sz < 8 || sz > total-start || ns > total-names || start < names+ns && names < start+sz {
		return nil, errImage
	}
	f := &fitFile{data: data, total: total, remaining: 64 << 20}
	nodeLimit, propLimit := 2048, 8192
	if tree != nil {
		if !tree.header(data[:total], start, names, ns, sz) {
			return nil, errImage
		}
		nodeLimit, propLimit = 16384, 65536
	}
	b := data[start : start+sz]
	table := data[names : names+ns]
	var stack []string
	nodes, props := 0, 0
	prefix := ""
	for i := 0; i+4 <= len(b); {
		op := be(b, i)
		i += 4
		switch op {
		case 1:
			n := bytes.IndexByte(b[i:min(len(b), i+256)], 0)
			if n < 0 || !nameOK(b[i:i+n]) || len(stack) >= 32 || nodes >= nodeLimit || nodes > 0 && len(stack) == 0 {
				return nil, errImage
			}
			if tree != nil && !tree.begin(prefix, string(b[i:i+n]), start+((i+n+4)&^3)) {
				return nil, errImage
			}
			stack = append(stack, string(b[i:i+n]))
			prefix = strings.Join(stack, "/")
			nodes++
			i = (i + n + 4) &^ 3
		case 2:
			if len(stack) == 0 {
				return nil, errImage
			}
			stack = stack[:len(stack)-1]
			prefix = strings.Join(stack, "/")
		case 3:
			if len(stack) == 0 || i+8 > len(b) || props >= propLimit {
				return nil, errImage
			}
			props++
			sz, off := be(b, i), be(b, i+4)
			i += 8
			if off >= ns || sz > len(b)-i {
				return nil, errImage
			}
			n := bytes.IndexByte(table[off:min(ns, off+129)], 0)
			if n < 0 || !nameOK(table[off:off+n]) {
				return nil, errImage
			}
			prop := property{prefix, string(table[off : off+n]), b[i : i+sz]}
			if tree == nil {
				f.props = append(f.props, prop)
			} else if !tree.add(prop, start+i-12) {
				return nil, errImage
			}
			i = (i + sz + 3) &^ 3
		case 4:
		case 9:
			if nodes == 0 || len(stack) > 0 {
				return nil, errImage
			}
			return f, nil
		default:
			return nil, errImage
		}
	}
	return nil, errImage
}
func (f *fitFile) images() []payload {
	var ordered []string
	nodes := map[string]map[string][]byte{}
	for _, p := range f.props {
		if !p.image() {
			continue
		}
		if nodes[p.node] == nil {
			if len(ordered) >= 64 {
				continue
			}
			ordered = append(ordered, p.node)
			nodes[p.node] = map[string][]byte{}
		}
		nodes[p.node][p.name] = p.raw
	}
	var out []payload
	for _, node := range ordered {
		fields := nodes[node]
		raw, ok := fields["data"]
		if !ok {
			if len(fields["data-size"]) != 4 {
				continue
			}
			n, at := be(fields["data-size"], 0), 0
			if position, has := fields["data-position"]; has && len(position) == 4 {
				at = be(position, 0)
			} else if offset := fields["data-offset"]; !has && len(offset) == 4 {
				at = (f.total+3)&^3 + be(offset, 0)
			} else {
				continue
			}
			if n > len(f.data)-at {
				continue
			}
			raw = f.data[at : at+n]
		}
		method := fitText(fields["compression"])
		if method != "" && method != "none" {
			if f.remaining <= 0 {
				break
			}
			var e error
			switch method {
			case "gzip", "lzma":
				raw, e = decompress(raw, method, f.remaining+1)
			case "lzo":
				raw, e = lzop(raw, f.remaining)
			default:
				continue
			}
			f.remaining -= int64(len(raw))
			if e != nil || f.remaining < 0 {
				continue
			}
		}
		if len(raw) > 0 {
			out = append(out, payload{node, raw})
		}
	}
	return out
}
