package stationimage

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
)

// BootTree provides only the FDT operations used for RAM boot. Edits are
// recorded against immutable input offsets and emitted together. The reserve
// map, original property data, phandles and string offsets remain intact.
type BootTree struct {
	raw          []byte
	nodes        map[string]*bootNode
	edits        map[int]treeEdit
	statusOffset int
}

type bootNode struct {
	afterName int
	children  []string
	props     []string
	offsets   map[string]int
}

type treeEdit struct {
	end int
	raw []byte
}

func ParseBootTree(data []byte) (*BootTree, error) {
	if len(data) > 2<<20 {
		return nil, errImage
	}
	t := &BootTree{nodes: make(map[string]*bootNode), edits: make(map[int]treeEdit)}
	if _, err := parseFDT(data, t); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *BootTree) header(data []byte, start, names, ns, sz int) bool {
	// Only edit a canonical v17 layout, with the reservation list in
	// front and the string table after the aligned structure.
	at := be(data, 16)
	if at < 40 || at%8 != 0 || start+sz > names || sz%4 != 0 {
		return false
	}
	for ; at+16 <= start; at += 16 {
		if [16]byte(data[at:at+16]) == [16]byte{} {
			t.raw = data
			t.statusOffset = bytes.Index(data[names:names+ns], []byte("status\x00"))
			return true
		}
	}
	return false
}

func (t *BootTree) begin(parent, name string, afterName int) bool {
	id := ""
	if len(t.nodes) == 0 {
		if name != "" {
			return false
		}
	} else {
		p := t.nodes[parent]
		id = parent + "/" + name
		if p == nil || name == "" || name == "." || name == ".." || len(id) > 4096 || t.nodes[id] != nil {
			return false
		}
		p.children = append(p.children, name)
	}
	t.nodes[id] = &bootNode{afterName: afterName, offsets: make(map[string]int)}
	return true
}

func (t *BootTree) add(prop property, offset int) bool {
	n := t.nodes[prop.node]
	if n == nil || prop.name == "" || n.offsets[prop.name] != 0 || len(n.children) != 0 {
		return false
	}
	n.props = append(n.props, prop.name)
	n.offsets[prop.name] = offset
	return true
}

func (t *BootTree) node(path string) *bootNode {
	if path == "/" {
		path = ""
	}
	return t.nodes[path]
}

func (t *BootTree) List(path string, properties bool) ([]string, error) {
	n := t.node(path)
	if n == nil {
		return nil, errImage
	}
	if properties {
		return slices.Clone(n.props), nil
	}
	return slices.Clone(n.children), nil
}

func (t *BootTree) Text(path, key string) string {
	n := t.node(path)
	if n == nil || n.offsets[key] == 0 {
		return ""
	}
	pos := n.offsets[key]
	end := pos + 12 + be(t.raw, pos+4)
	v := t.raw[pos+12 : end]
	if len(v) == 0 || v[len(v)-1] != 0 {
		return ""
	}
	return strings.ReplaceAll(string(v[:len(v)-1]), "\x00", " ")
}

func (t *BootTree) RemoveChosen(key string) error {
	n := t.node("/chosen")
	if n == nil || n.offsets[key] == 0 || (key != "bootargs" && !strings.HasPrefix(key, "linux,uefi-")) {
		return errImage
	}
	at := n.offsets[key]
	t.edits[at] = treeEdit{end: (at + 12 + be(t.raw, at+4) + 3) &^ 3}
	return nil
}

func (t *BootTree) Disable(path string) error {
	n := t.node(path)
	if n == nil || path == "/" || path == "" {
		return errImage
	}
	at, end := n.afterName, n.afterName
	if p := n.offsets["status"]; p != 0 {
		at, end = p, (p+12+be(t.raw, p+4)+3)&^3
	}
	offset := t.statusOffset
	if offset < 0 {
		offset = be(t.raw, 32)
	}
	// FDT_PROP, length (including NUL), name offset and aligned string.
	v := make([]byte, 24)
	binary.BigEndian.PutUint32(v, 3)
	binary.BigEndian.PutUint32(v[4:], 9)
	binary.BigEndian.PutUint32(v[8:], uint32(offset))
	copy(v[12:], "disabled")
	t.edits[at] = treeEdit{end: end, raw: v}
	return nil
}

func (t *BootTree) MarshalBinary() ([]byte, error) {
	positions := make([]int, 0, len(t.edits))
	for offset := range t.edits {
		positions = append(positions, offset)
	}
	slices.Sort(positions)
	names, ns, sz := be(t.raw, 12), be(t.raw, 32), be(t.raw, 36)
	result := make([]byte, 0, len(t.raw)+24*len(positions)+7)
	cursor := 0
	for _, at := range positions {
		edit := t.edits[at]
		if at < cursor || edit.end > names {
			return nil, errImage
		}
		result = append(result, t.raw[cursor:at]...)
		result = append(result, edit.raw...)
		cursor = edit.end
	}
	delta := len(result) - cursor
	result = append(result, t.raw[cursor:names+ns]...)
	if t.statusOffset < 0 {
		result = append(result, "status\x00"...)
		ns += 7
	}
	binary.BigEndian.PutUint32(result[4:], uint32(len(result)))
	binary.BigEndian.PutUint32(result[12:], uint32(names+delta))
	binary.BigEndian.PutUint32(result[32:], uint32(ns))
	binary.BigEndian.PutUint32(result[36:], uint32(sz+delta))
	if _, err := ParseBootTree(result); err != nil {
		return nil, err
	}
	return result, nil
}
