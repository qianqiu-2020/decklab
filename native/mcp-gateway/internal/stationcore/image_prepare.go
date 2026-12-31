//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
)

var imageLabel = regexp.MustCompile(`(?i)^Debian-[0-9]+-[a-z0-9]+-(K[13])(?:-v[a-z0-9.]+)?(?:-[0-9]{8,14})?\.(?:tar\.gz|tgz|zip)$`)

func checkPackageFamily(chip, name string, prepared object) error {
	if chip != "k1" && chip != "k3" {
		return nil
	}
	if families, ok := prepared["chip_families"].([]any); ok && len(families) > 0 {
		for _, f := range families {
			if f == chip {
				return nil
			}
		}
	} else if parts := imageLabel.FindStringSubmatch(name); len(parts) == 0 || strings.EqualFold(parts[1], chip) {
		return nil
	}
	return problem(409, "镜像与当前 "+strings.ToUpper(chip)+" 设备不匹配，请重新选择镜像。")
}
func (s *Station) imageDir(digest string) string {
	return filepath.Join(s.flashRoot(), "images", digest)
}
func imageArtifact(record *stationartifact.Record, reader *stationartifact.Reader) object {
	return object{"id": record.ID, "name": record.Name, "size": record.Size, "sha256": record.SHA256, "path": reader.Name()}
}
func (s *Station) openPreparation(digest string) (string, string, error) {
	bad := problem(409, "image preparation directory changed")
	if !stationtask.ValidDigest(digest) {
		return "", "", bad
	}
	dir := s.imageDir(digest)
	if e := os.MkdirAll(filepath.Dir(dir), 0700); e != nil {
		return "", "", bad
	}
	if !stationpath.Physical(filepath.Dir(dir)) {
		return "", "", bad
	}
	root, e := os.OpenRoot(filepath.Dir(dir))
	if e != nil {
		return "", "", bad
	}
	defer root.Close()
	seal := "prepared-" + digest + ".json"
	if info, e := root.Lstat(digest); e == nil {
		if !info.IsDir() {
			return "", "", bad
		}
		info, e := root.Lstat(filepath.Join(digest, seal))
		if errors.Is(e, fs.ErrNotExist) {
			// A previous eviction may have left independent flash files here.
			// Without a seal, old metadata must never describe a new extraction.
			meta := filepath.Join(digest, "image-metadata.json")
			if file, err := root.Lstat(meta); err == nil {
				if !file.Mode().IsRegular() || !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
					return "", "", bad
				}
				doc, err := stationflash.ReadReceipt(dir, file.Name(), 8<<20)
				if _, ok := doc["payload_metadata"]; err != nil || !ok || usbNumber(doc, "metadata_version") <= 0 || root.Remove(meta) != nil {
					return "", "", bad
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", "", bad
			}
		} else if e != nil || !info.Mode().IsRegular() {
			return "", "", bad
		}
	} else if !errors.Is(e, fs.ErrNotExist) {
		return "", "", bad
	}
	if e = root.Mkdir(digest, 0700); e != nil && !errors.Is(e, fs.ErrExist) {
		return "", "", bad
	}
	if !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
		return "", "", bad
	}
	return dir, seal, nil
}

// Only roll back files produced by this attempt. A digest directory is
// shared with previews and writes, even when the extraction is gone.
func discardFailedPreparation(dir, seal string, existing map[string]bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if existing[name] {
			continue
		}
		if entry.IsDir() && (strings.HasPrefix(name, "image-") || name == "payload") {
			root.RemoveAll(name)
		} else if entry.Type().IsRegular() && (name == seal || strings.HasPrefix(name, ".preparing-") ||
			strings.HasPrefix(name, "sparse-") && strings.HasSuffix(name, ".raw")) {
			root.Remove(name)
		}
	}
}

// Prepare and reuse only the digest-addressed directory. The executor checks
// source and member seals even when it returns a cached receipt.
func (j *job) prepareImage(row *stationartifact.Record, reader *stationartifact.Reader, check func() error, event stationflash.EventSink) (object, error) {
	s := j.s
	if row.Direction != "upload" || !stationtask.ValidDigest(row.SHA256) {
		return nil, problem(409, "a sealed image artifact is required")
	}
	return j.flashWork(time.Hour, check, false, func(ctx context.Context) (object, error) {
		unlock, e := s.flashCache.imageLock(ctx, row.SHA256)
		if e != nil {
			return nil, e
		}
		defer unlock()
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		return j.prepareLocked(ctx, row, reader, event)
	})
}

// The digest lock also covers claiming and releasing the persistent hold.
func (j *job) prepareLocked(ctx context.Context, row *stationartifact.Record, reader *stationartifact.Reader, event stationflash.EventSink) (result object, err error) {
	s := j.s
	if e := reader.CheckSource(); e != nil {
		return nil, e
	}
	dir, seal, e := s.openPreparation(row.SHA256)
	if e != nil {
		return nil, e
	}
	budget, release, e := s.imageBudget(ctx, dir, row.Size, reader.LocalArchive())
	if e != nil {
		return nil, e
	}
	defer release()
	artifact := imageArtifact(row, reader)
	req := object{"version": 1, "artifact": artifact, "workspace": dir, "max_expanded_bytes": imageExpansionLimit, "max_cache_bytes": budget.total}
	op := "prepare-image"
	origin, e := s.controllerOrigin(ctx, row)
	if e != nil {
		return nil, e
	}
	if origin != nil {
		op = "prepare-directory"
		req["directory_source"] = origin.Root
	}
	if event == nil {
		timing, e := j.imageTiming(row, origin)
		if e != nil {
			return nil, e
		}
		defer timing.finish(&err)
		event = j.prepSink(timing)
	}
	run := s.flashRun
	_, statErr := os.Lstat(filepath.Join(dir, seal))
	fresh := errors.Is(statErr, fs.ErrNotExist)
	var existing map[string]bool
	if fresh {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, problem(409, "image preparation directory changed")
		}
		existing = make(map[string]bool, len(entries))
		for _, entry := range entries {
			existing[entry.Name()] = true
		}
	}
	local := fresh && op == "prepare-image" && s.config.LocalImport != nil && strings.HasSuffix(strings.ToLower(row.Name), ".tar.gz") && s.useRapidGzip()
	if local {
		run = s.config.LocalImport
		ctx = stationflash.WithEvidence(ctx, s.config.Version)
	}
	value, e := run(ctx, op, req, event)
	if confirmedCleanup(e) {
		// A child opens the pathname independently. Never reuse a new
		// receipt if the source changed while the child was reading it.
		changed := reader.CheckSource()
		if e == nil {
			e = changed
		}
		if e != nil && fresh {
			_, statErr := os.Lstat(filepath.Join(dir, seal))
			if (changed != nil || errors.Is(statErr, fs.ErrNotExist)) && stationflash.OwnedWorkspace(s.flashRoot(), dir) {
				discardFailedPreparation(dir, seal, existing)
			}
		}
	}
	if e != nil {
		var failure *stationflash.Failure
		if fresh && errors.As(e, &failure) && failure.Code == "image-cache-quota" && !failure.CleanupUnknown {
			return nil, imageShortfall(row.Size, budget, e)
		}
		return nil, e
	}
	if path := value["receipt_path"]; path != nil && path != "" {
		if path != filepath.Join(dir, seal) {
			return nil, problem(502, "image receipt outside preparation directory")
		}
		invocation := value
		value, e = stationflash.ReadReceipt(dir, seal, 16<<20)
		if e != nil {
			return nil, e
		}
		value["reused"] = invocation["reused"] == true
		// These describe this invocation, not the cached preparation.
		delete(value, "decoder")
		delete(value, "parallel_readback")
		if local && invocation["reused"] == false && invocation["artifact_sha256"] == row.SHA256 {
			switch invocation["decoder"] {
			case "pgzip", "rapidgzip":
				value["decoder"] = invocation["decoder"]
				if invocation["parallel_readback"] == true {
					value["parallel_readback"] = true
				}
			}
		}
	}
	files, _ := value["files"].([]any)
	if value["artifact_sha256"] != row.SHA256 || len(files) == 0 {
		return nil, problem(502, "invalid image preparation receipt")
	}
	if e = stationflash.PreparedMetadata(ctx, s.flashRoot(), dir, value, event); e != nil {
		return nil, e
	}
	if origin != nil {
		if _, e = s.controllerOrigin(ctx, row); e != nil {
			return nil, e
		}
		if len(origin.Choice) > 0 {
			value["table_choice"] = origin.Choice
		}
	}
	now := time.Now()
	os.Chtimes(dir, now, now)
	return value, nil
}

type imageSources struct {
	timing    *previewTiming
	catalog   map[string]object
	artifacts map[string]object
	dirs      []string
	readers   map[string]*stationartifact.Reader
	sealed    map[string]stationflash.SealedPayload
}

func (i *imageSources) close() {
	for _, f := range i.readers {
		f.Close()
	}
}
func (a *diskAttempt) previewSources(j *job, in object) (imageSources, error) {
	m := imageSources{readers: map[string]*stationartifact.Reader{}, sealed: map[string]stationflash.SealedPayload{}, catalog: map[string]object{}, artifacts: map[string]object{}}
	ids := stationflash.SourceIDs(in)
	rows := map[string]*stationartifact.Record{}
	for _, id := range ids {
		if e := a.check(j); e != nil {
			return m, e
		}
		if !a.storage {
			if _, e := j.s.artifacts.Claim(j.ctx, id, a.owner(), a.q.TaskID); e != nil {
				return m, e
			}
		}
		row, reader, e := j.s.artifacts.ReadImage(j.ctx, id, a.owner(), a.q.TaskID)
		if e != nil {
			return m, e
		}
		m.readers[id] = reader
		if row.Direction != "upload" || row.Size <= 0 || (row.State != "claimed" && !(a.storage && row.State == "ready")) || !stationtask.ValidDigest(row.SHA256) {
			return m, problem(409, "flash image must be sealed")
		}
		rows[id], m.artifacts[id] = row, imageArtifact(row, reader)
		m.sealed[text(m.artifacts[id], "path")] = stationflash.SealedPayload{File: reader.File, SHA256: row.SHA256}
	}
	source := rows[text(in, "artifact_id")]
	companion := rows[text(in, "firmware_artifact_id")]
	a.workspace = j.s.imageDir(source.SHA256)
	for _, id := range ids {
		if dir := j.s.imageDir(rows[id].SHA256); dir != a.workspace {
			m.dirs = append(m.dirs, dir)
		}
	}
	slices.Sort(m.dirs)
	m.dirs = slices.Compact(m.dirs)
	if m.dirs == nil {
		m.dirs = []string{}
	}
	if !a.storage {
		q := a.record("details")
		var e error
		q.Details, e = flashDocument(object{"workspace": a.workspace, "source_workspaces": m.dirs, "preview_intent": in, "preview_source": stationflash.Public(m.artifacts[source.ID])}, 65536)
		if e != nil {
			return m, e
		}
		if e = a.persist(j, q); e != nil {
			return m, e
		}
	}
	if companion != nil {
		if err := stationflash.CheckCompanion(source.SHA256, companion.SHA256, nil); err != nil {
			return m, err
		}
	}
	var e error
	m.timing, e = a.previewTiming(j, source)
	if e != nil {
		return m, e
	}
	for _, id := range ids {
		prep, e := j.prepareImage(rows[id], m.readers[id], func() error { return a.check(j) }, m.timing.wrap(a.events(j)))
		if e != nil {
			return m, e
		}
		if e = checkPackageFamily(text(a.profile, "chip_family"), rows[id].Name, prep); e != nil {
			return m, e
		}
		if id == text(in, "firmware_artifact_id") {
			if e = stationflash.CheckCompanion(source.SHA256, companion.SHA256, prep); e != nil {
				return m, e
			}
		}
		m.catalog[id] = prep
	}
	return m, nil
}
