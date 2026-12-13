package stationflash

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

// Derive presentation data only from the sealed set. The executor remains
// the sole source of offsets for a flash command.
type preparedPackage struct {
	dir, root string
	files     map[string]Document
	expanded  Document
}

func (p preparedPackage) payload(name string) Document {
	if v := str(p.expanded, name); v != "" {
		name = v
	}
	return p.files[name]
}
func (p preparedPackage) describe(result Document, raw []any) error {
	if len(raw) == 0 {
		return nil
	}
	if p.files["fastboot.yaml"] != nil {
		b, e := p.member("fastboot.yaml")
		if e != nil {
			return e
		}
		// Only the JSON form has a structured support list. Other YAML remains
		// subject to the executor's platform check.
		var recipe Document
		if json.Unmarshal(b, &recipe) == nil {
			if support, ok := recipe["support"].([]any); ok {
				var k1, k3 bool
				for _, name := range support {
					switch name {
					case "k1x", "k1pro":
						k1 = true
					case "k3":
						k3 = true
					}
				}
				found := []any{}
				if k1 {
					found = append(found, "k1")
				}
				if k3 {
					found = append(found, "k3")
				}
				result["chip_families"] = found
			}
		}
	}
	for _, v := range raw {
		t, _ := v.(Document)
		name := str(t, "name")
		if name == "partition_flash.json" || p.files[name] == nil {
			continue
		}
		spec, e := p.record(name)
		if e != nil {
			return e
		}
		t["sha256"] = p.files[name]["sha256"]
		members, e := values(spec, "partitions")
		if e != nil {
			return e
		}
		parts, e := values(t, "partitions")
		if e != nil {
			return e
		}
		if len(members) != len(parts) {
			return changedTable()
		}
		for i, v := range parts {
			part, _ := v.(Document)
			m, _ := members[i].(Document)
			if str(part, "name") == "" || part["name"] != m["name"] {
				return changedTable()
			}
			part["offset"], part["size"], part["remaining"] = sizeBytes(m["offset"]), sizeBytes(m["size"]), m["size"] == "-"
			if file := p.payload(str(part, "payload")); file != nil {
				part["payload_size"], part["sha256"] = file["size"], file["sha256"]
			}
		}
	}
	if e := p.firmware(result); e != nil {
		return e
	}
	result["layout_version"] = 2
	return nil
}
func changedTable() error {
	return &Failure{Status: 409, Message: "分区表或刷机配置已变化，请重新准备镜像"}
}
func (p preparedPackage) member(name string) ([]byte, error) {
	m := p.files[name]
	n := count64(m["size"])
	if n < 0 || n > 1<<20 || !filepath.IsLocal(name) {
		return nil, changedTable()
	}
	f, e := payloadFile([]string{p.dir}, filepath.Join(p.root, name))
	if e != nil {
		return nil, changedTable()
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, n+1))
	if e != nil || int64(len(b)) != n || checksum(b) != m["sha256"] {
		return nil, changedTable()
	}
	return b, nil
}
func (p preparedPackage) record(name string) (Document, error) {
	if p.files[name] == nil {
		return nil, nil
	}
	b, e := p.member(name)
	if e != nil {
		return nil, e
	}
	value, e := strictjson.Decode(b)
	doc, ok := value.(Document)
	if e != nil || !ok {
		return nil, changedTable()
	}
	return doc, nil
}
func sizeBytes(value any) any {
	var s string
	switch n := value.(type) {
	case json.Number:
		s = n.String()
	case string:
		s = n
	default:
		return nil
	}
	shift := 0
	if len(s) > 0 {
		if i := strings.IndexByte("KMG", s[len(s)-1]); i >= 0 {
			shift = (i + 1) * 10
			s = s[:len(s)-1]
		}
	}
	if s == "" || len(s) > 18 {
		return nil
	}
	n, e := strconv.ParseUint(s, 10, 64)
	if e != nil || n > math.MaxInt64>>shift {
		return nil
	}
	return n << shift
}

func PreparedMetadata(ctx context.Context, base, dir string, value Document, sink EventSink) error {
	if !OwnedWorkspace(base, dir) {
		return staleLoader
	}
	p := preparedPackage{dir: dir, root: str(value, "root_path"), files: map[string]Document{}, expanded: sub(value, "expanded_files")}
	files, e := values(value, "files")
	if e != nil {
		return e
	}
	for _, v := range files {
		item, _ := v.(Document)
		name := str(item, "name")
		if name == "" || p.files[name] != nil {
			return changedTable()
		}
		p.files[name] = item
	}
	tables, e := values(value, "catalogue")
	if e != nil {
		return e
	}
	const filename = "image-metadata.json"
	summary := filepath.Join(dir, filename)
	var metadata []any
	if _, e := os.Lstat(summary); e == nil {
		cached, e := ReadReceipt(dir, filename, 8<<20)
		if e != nil {
			return e
		}
		metadata, e = values(cached, "payload_metadata")
		if e != nil {
			return e
		}
	} else if errors.Is(e, fs.ErrNotExist) {
		if sink != nil {
			if e := sink(Document{"event": "phase", "phase": "reading-payload-metadata"}); e != nil {
				return e
			}
		}
		writes := []any{}
		add := func(part, name string) {
			if file := p.payload(name); file != nil {
				w := maps.Clone(file)
				w["partition"], w["kind"], w["storage"], w["path"] = part, "partition", "image", filepath.Join(p.root, str(file, "name"))
				writes = append(writes, w)
			}
		}
		if len(tables) == 0 {
			add("", "image.raw")
		}
		for _, v := range tables {
			t, _ := v.(Document)
			parts, e := values(t, "partitions")
			if e != nil {
				return e
			}
			for _, v := range parts {
				part, _ := v.(Document)
				add(str(part, "name"), str(part, "payload"))
			}
		}
		rows, err := PayloadMetadata(ctx, base, []string{dir}, Document{"plan": Document{"writes": writes}}, nil)
		if err != nil {
			return err
		}
		metadata = rows
		b, err := json.Marshal(Document{"payload_metadata": metadata})
		if err != nil || len(b) > 8<<20 {
			return badPlan("invalid image metadata cache")
		}
		if err = stationowner.ReplacePrivate(summary, b, ctx.Err); err != nil {
			return err
		}
	} else {
		return e
	}
	if e := p.describe(value, tables); e != nil {
		return e
	}
	value["payload_metadata"] = metadata
	return nil
}
