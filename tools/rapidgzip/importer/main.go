// The import helper has no USB, URL, planning or writing entry point.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"goflash/internal/flashplan"
)

func main() {
	enc := json.NewEncoder(os.Stdout)
	var mu sync.Mutex
	emit := func(ev flashplan.Event) error {
		mu.Lock()
		defer mu.Unlock()
		return enc.Encode(ev)
	}
	if err := prepare(os.Args[1:], emit); err != nil {
		_ = emit(flashplan.Event{Event: "error", Code: flashplan.ErrorCode(err), Message: err.Error()})
		os.Exit(1)
	}
}

func prepare(args []string, emit flashplan.Emit) error {
	invalid := errors.New("invalid local image import request")
	if len(args) != 3 || args[0] != "prepare-image" || args[1] != "--request" || !filepath.IsAbs(args[2]) {
		return invalid
	}
	f, err := os.Open(args[2])
	if err != nil {
		return invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	f.Close()
	if err != nil || len(data) > 8<<20 || flashplan.CheckUniqueJSON(data) != nil {
		return invalid
	}
	var q flashplan.Request
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&q) != nil || q.DirectorySource != "" || q.Artifact == nil ||
		!strings.HasSuffix(strings.ToLower(q.Artifact.Name), ".tar.gz") || q.IdentityOnly || q.BootMaterials != nil || q.Profile.RAMLoaderProtocol != "" {
		return invalid
	}
	p, err := flashplan.PrepareImage(q, emit)
	if err != nil {
		return err
	}
	result := map[string]any{"ok": true, "artifact_sha256": p.ArtifactSHA256, "reused": p.Reused,
		"receipt_path": filepath.Join(q.Workspace, "prepared-"+p.ArtifactSHA256+".json")}
	if flashplan.ImportDecoder != "" {
		result["decoder"] = flashplan.ImportDecoder
	}
	return emit(flashplan.Event{Event: "result", Result: result})
}
