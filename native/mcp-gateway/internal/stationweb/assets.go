//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Only finished printing projects are downloadable. Keep source models out
// of the static directory, including when adding a new tray or preview.
var rackDownloads = map[string]string{
	"/static/wiring/u4f-kit.3mf":       "DeckLab-U4F.3mf",
	"/static/wiring/u4f-lite.3mf":      "DeckLab-U4F-Lite.3mf",
	"/static/wiring/u4f-tray.3mf":      "DeckLab-U4F-Tray.3mf",
	"/static/wiring/u4f-left.3mf":      "DeckLab-U4F-Left.3mf",
	"/static/wiring/u4f-lite-left.3mf": "DeckLab-U4F-Lite-Left.3mf",
}

type assetCache struct {
	allowed    map[string]bool
	mu         sync.Mutex
	compressed map[string][]byte
	size       int
}

func (a *assetCache) init(root string) {
	a.allowed = map[string]bool{
		"/": true, "/index.html": true,
		"/static/app.js":                         true,
		"/static/i18n.js":                        true,
		"/static/ui-common.js":                   true,
		"/static/flashing.js":                    true,
		"/static/board-tests.js":                 true,
		"/static/serial-progress.js":             true,
		"/static/root-ssh-policy.sh":             true,
		"/static/app.css":                        true,
		"/static/decklab.svg":                    true,
		"/static/decklab.png":                    true,
		"/static/icons.svg":                      true,
		"/static/icons-LICENSE.txt":              true,
		"/static/station-3d.js":                  true,
		"/static/wiring/u4-rack.glb":             true,
		"/static/wiring/u4f-rack.jpg":            true,
		"/static/wiring/u4f-lite-k1.jpg":         true,
		"/static/wiring/u4f-assembly.jpg":        true,
		"/static/wiring/u4f-lite-assembly.jpg":   true,
		"/static/wiring/u4f-ports.jpg":           true,
		"/static/wiring/com260-header.png":       true,
		"/static/wiring/pico-overview.png":       true,
		"/static/wiring/pico-uart.png":           true,
		"/static/wiring/muse-pi-pro.jpg":         true,
		"/static/wiring/controller-slots.png":    true,
		"/vendor/markdown-it/markdown-it.min.js": true,
		"/vendor/preact/preact.umd.js":           true,
		"/vendor/xterm.js":                       true,
		"/vendor/xterm.css":                      true,
		"/vendor/addon-fit.js":                   true,
		"/vendor/ace/ace.js":                     true,
		"/vendor/ace/mode-json.js":               true,
		"/vendor/ace/mode-yaml.js":               true,
		"/vendor/ace/theme-github.js":            true,
		"/vendor/ace/theme-tomorrow_night.js":    true,
	}
	for path := range rackDownloads {
		a.allowed[path] = true
	}
	a.compressed = map[string][]byte{}
	if root == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(root, "vendor", "novnc", "source.json"))
	var manifest struct{ Files map[string]any }
	if err == nil && json.Unmarshal(raw, &manifest) == nil {
		a.allowed["/vendor/novnc/source.json"] = true
		for name := range manifest.Files {
			if fs.ValidPath(name) && !strings.ContainsAny(name, "\\:") {
				a.allowed["/vendor/novnc/"+name] = true
			}
		}
	}
}

var quality = regexp.MustCompile(`^(?:0(?:\.\d{0,3})?|1(?:\.0{0,3})?)$`)

func encoding(h http.Header, small bool) string {
	q := map[string]float64{}
	for _, pair := range strings.Split(strings.ToLower(strings.Join(h.Values("Accept-Encoding"), ",")), ",") {
		parts := strings.Split(pair, ";")
		k := strings.TrimSpace(parts[0])
		if k == "x-gzip" {
			k = "gzip"
		}
		if !one(k, "gzip", "*", "identity") {
			continue
		}
		v := "1"
		for _, p := range parts[1:] {
			if name, val, _ := strings.Cut(p, "="); strings.TrimSpace(name) == "q" {
				v = strings.TrimSpace(val)
			}
		}
		q[k] = 0
		if quality.MatchString(v) {
			q[k], _ = strconv.ParseFloat(v, 64)
		}
	}
	zip, ok := q["gzip"]
	if !ok {
		zip = q["*"]
	}
	plain, explicit := q["identity"]
	if small && zip > 0 && (!explicit || zip >= plain) {
		return "gzip"
	}
	if wildcard, exists := q["*"]; plain > 0 || !explicit && (!exists || wildcard > 0) {
		return "identity"
	}
	return ""
}
func (a *assetCache) pack(key string, data []byte) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if value := a.compressed[key]; value != nil {
		return value
	}
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	w.Write(data)
	w.Close()
	if a.size+buf.Len() > 1<<20 || len(a.compressed) >= 128 {
		clear(a.compressed)
		a.size = 0
	}
	a.compressed[key] = buf.Bytes()
	a.size += buf.Len()
	return buf.Bytes()
}
func (a *assetCache) serve(w http.ResponseWriter, r *http.Request, root string) {
	name := r.URL.Path
	if !a.allowed[name] {
		http.NotFound(w, r)
		return
	}
	if name == "/" {
		name = "/index.html"
	}
	f, e := os.OpenInRoot(root, name[1:])
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	small := info.Size() <= 512<<10
	coding := encoding(r.Header, small && r.Header.Get("Range") == "")
	if coding == "" {
		http.Error(w, "No acceptable content encoding", 406)
		return
	}
	var data []byte
	hash := sha256.New()
	if small {
		data, e = io.ReadAll(io.LimitReader(f, (512<<10)+1))
		if e != nil || int64(len(data)) != info.Size() {
			backendError(w)
			return
		}
		hash.Write(data)
	} else {
		if _, e = io.Copy(hash, f); e != nil {
			backendError(w)
			return
		}
		if _, e = f.Seek(0, 0); e != nil {
			backendError(w)
			return
		}
	}
	key := fmt.Sprintf("%x", hash.Sum(nil))
	etag := `W/"` + key + "-" + coding + `"`
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Vary", "Accept-Encoding")
	h.Set("Cache-Control", "no-cache, must-revalidate")
	for _, val := range strings.Split(strings.Join(r.Header.Values("If-None-Match"), ","), ",") {
		if tag := strings.TrimSpace(val); tag == "*" || strings.TrimPrefix(tag, "W/") == etag[2:] {
			w.WriteHeader(304)
			return
		}
	}
	t := mime.TypeByExtension(filepath.Ext(name))
	if strings.HasSuffix(name, ".js") {
		t = "text/javascript; charset=utf-8"
	}
	if filename, ok := rackDownloads[name]; ok {
		t = "model/3mf"
		h.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	}
	if t == "" {
		t = "application/octet-stream"
	}
	h.Set("Content-Type", t)
	size := info.Size()
	if coding == "gzip" {
		h.Set("Content-Encoding", "gzip")
		data = a.pack(key, data)
		size = int64(len(data))
	}
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Last-Modified", info.ModTime().UTC().Format(http.TimeFormat))
	w.WriteHeader(200)
	if r.Method == "HEAD" {
		return
	}
	if small {
		w.Write(data)
	} else {
		io.Copy(w, f)
	}
}
