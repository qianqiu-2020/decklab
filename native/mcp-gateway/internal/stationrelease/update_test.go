package stationrelease

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestUpdateLatestPinned(t *testing.T) {
	for _, base := range []string{"", "https://example.test/repository/public/components"} {
		c := &Channel{base: base, version: "1.0.0", client: &http.Client{}}
		version := "1.0.1"
		name := "decklab_" + version + "_amd64.deb"
		content := []byte("fake test package")
		sha := fmt.Sprintf("%x", sha256.Sum256(content))
		latest := strings.TrimSuffix(githubTags, "tags/v") + "latest"
		asset := project + "/releases/download/v" + version + "/" + name
		item := object{"name": name, "size": len(content), "digest": "sha256:" + sha, "browser_download_url": asset, "state": "uploaded"}
		data := object{"tag_name": "v" + version, "draft": false, "prerelease": false, "assets": []object{item}, "body": " notes "}
		if c.Internal() {
			latest = base + "/latest.json"
			asset = base + "/v" + version + "/" + name
			item["sha256"] = sha
			data = object{"schema": 1, "version": version, "edition": "internal", "packages": object{"linux": item}, "notes": " notes "}
		}
		mac := "decklab-" + version + "-macos-arm64-complete.zip"
		macEntry := object{"name": mac, "size": len(content), "sha256": sha}
		if c.Internal() {
			data["packages"].(object)["darwin"] = macEntry
		} else {
			macEntry["state"], macEntry["digest"] = "uploaded", "sha256:"+sha
			macEntry["browser_download_url"] = strings.TrimSuffix(asset, name) + mac
		}
		// Earlier releases also advertised a standalone Web archive.
		legacy := "decklab-web-assets_" + version + "_amd64.zip"
		if c.Internal() {
			data["components"] = object{"linux-web-assets": object{"name": legacy, "size": len(content), "sha256": sha}}
		} else {
			data["assets"] = []object{item, macEntry, {"name": legacy, "size": len(content), "digest": "sha256:" + sha, "state": "uploaded", "browser_download_url": strings.TrimSuffix(asset, name) + legacy}}
		}
		c.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			var b []byte
			switch r.URL.String() {
			case latest:
				b, _ = json.Marshal(data)
			case asset:
				b = content
			default:
				t.Fatalf("unplanned URL %s", r.URL)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b))}, nil
		})
		release, e := c.Latest(t.Context())
		if e != nil || release.Version != version || release.Notes != "notes" || c.version != "1.0.0" {
			t.Fatal(e)
		}
		if _, err := release.Package("linux-web-assets", legacy); err == nil {
			t.Fatal("offered retired component")
		}
		if p, err := release.Package("darwin", mac); err != nil || p.SHA256 != sha || p.Name != mac {
			t.Fatal("missing Apple silicon release", p, err)
		}
		pkg, e := release.Package("linux", name)
		if e != nil || pkg.Metadata()["url"] != asset || pkg.SHA256 != sha {
			t.Fatal(pkg, e)
		}
		if c.Download(t.Context(), pkg, io.Discard) == nil || release.Download(t.Context(), pkg, io.Discard) != nil {
			t.Fatal("cross-version download")
		}
		if c.Internal() {
			item["sha256"] = "invalid"
		} else {
			item["browser_download_url"] = "https://example.test/unrelated"
		}
		release, e = c.Latest(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		if _, e = release.Package("linux", name); e == nil {
			t.Fatal("unverified entry")
		}
		data["edition"] = "community"
		data["prerelease"] = true
		if _, e = c.Latest(t.Context()); e == nil {
			t.Fatal("wrong channel or prerelease")
		}
	}
}
