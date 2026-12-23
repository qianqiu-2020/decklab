package stationcases

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

func readCatalogueObject(path string) (object, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 512 << 10
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) > limit || !utf8.Valid(raw) {
		return nil, ErrReleaseIndex
	}
	if filepath.Base(path) == "release-batch.json" {
		v, err := strictjson.Decode(raw)
		if doc, ok := v.(object); err == nil && ok {
			return doc, nil
		}
		return nil, ErrReleaseIndex
	}
	var doc object
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return nil, ErrReleaseIndex
	}
	return doc, nil
}

// Older catalogues kept login actions in the installation's compatibility
// table. Resolve them exactly once, before comparing the full definitions.
func readCatalogue(dir, root string) (object, error) {
	doc, err := readCatalogueObject(filepath.Join(dir, "visual-cases.json"))
	if err != nil {
		return nil, err
	}
	var legacy object
	rows, _ := doc["gui_checks"].([]any)
	for _, raw := range rows {
		row, _ := raw.(object)
		if _, explicit := row["login_action"]; explicit || row["session"] != "login" || root == "" {
			continue
		}
		if legacy == nil {
			legacy, err = readCatalogueObject(filepath.Join(root, "legacy-components.json"))
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return nil, ErrReleaseIndex
			}
		}
		actions, _ := legacy["login_actions"].(object)
		if action := str(actions[str(row["id"])]); action != "" {
			row["login_action"] = action
		}
	}
	return doc, nil
}

// InstalledCatalogue selects the same definitions for the collector and the
// GUI runner. An upgrade can leave an older conffile ahead of the new bundle.
// Only an identical suite without its own index may use the packaged index.
// Never write the selection back or combine different catalogue revisions.
func InstalledCatalogue(base, root string) (object, error) {
	paths := []string{base}
	if runtime.GOOS != "windows" {
		paths = append(paths, "/etc/decklab")
	}
	for _, dir := range append(paths, root) {
		if dir == "" {
			continue
		}
		doc, err := readCatalogue(dir, root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, ErrReleaseIndex
		}
		if _, explicit := doc["release_plan"]; !explicit && root != "" && dir != root {
			if bundle, err := readCatalogue(root, root); err == nil {
				if plan, ok := bundle["release_plan"]; ok {
					delete(bundle, "release_plan")
					if reflect.DeepEqual(doc, bundle) {
						doc["release_plan"] = plan
					}
				}
			}
		}
		return doc, nil
	}
	return nil, os.ErrNotExist
}

func InstalledReleaseIndex(base, root string) (*ReleaseIndex, error) {
	doc, err := InstalledCatalogue(base, root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, ok := doc["release_plan"]
	if !ok {
		return nil, nil
	}
	profiles, err := objects(doc["gui_checks"])
	if err != nil {
		return nil, ErrReleaseIndex
	}
	idx, err := CatalogueIndex(doc, profiles, root)
	if err == nil && root != "" {
		// Missing pins do not change ordinary plans. Never source extra
		// cross-chip permissions from the mutable data or config directory.
		path := filepath.Join(root, "release-batch.json")
		if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() {
			if extra, e := readCatalogueObject(path); e == nil {
				idx.attachBatch(extra)
			}
		}
	}
	return idx, err
}
