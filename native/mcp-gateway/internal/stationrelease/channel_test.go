package stationrelease

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestBoardPluginReleaseChannels(t *testing.T) {
	const version = "1.2.3"
	const key = "linux-modbus-driver"
	const name = "decklab-modbus-driver-1.2.3-linux-amd64.tar.gz"
	const content = "local package test"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	for _, edition := range []string{"community", "internal"} {
		t.Run(edition, func(t *testing.T) {
			root := t.TempDir()
			write := func(file, value string) {
				if e := os.WriteFile(filepath.Join(root, file), []byte(value), 0600); e != nil {
					t.Fatal(e)
				}
			}
			if _, e := Open(root, version); e == nil {
				t.Fatal("missing marker")
			}
			write("release-edition.txt", edition)
			base := "https://example.test/repository/public/components"
			addr, artifact := githubTags+version, project+"/releases/download/v"+version+"/"+name
			entry := object{"name": name, "size": len(content), "state": "uploaded", "browser_download_url": artifact, "digest": "sha256:" + digest}
			meta := object{"tag_name": "v" + version, "draft": false, "prerelease": false, "assets": []object{entry}}
			if edition == "internal" {
				if _, e := Open(root, version); e == nil {
					t.Fatal("internal missing settings downgraded")
				}
				write("update-channel.json", fmt.Sprintf(`{"nexus_base":%q}`, base))
				addr, artifact = base+"/v"+version+"/release.json", base+"/v"+version+"/"+name
				meta = object{"schema": 1, "edition": edition, "version": version, "components": object{key: entry}}
				entry["sha256"] = digest
			}
			c, e := Open(root, version)
			if e != nil {
				t.Fatal(e)
			}
			for _, target := range []string{"http://github.com/a", base + "/../outside", base + "/v1.2.3/%2foutside", "https://unrelated.example.test/data"} {
				u, _ := url.Parse(target)
				if c.allowed(u) {
					t.Fatal("accepted unrelated redirect")
				}
			}
			data := content
			c.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				var raw []byte
				switch r.URL.String() {
				case addr:
					raw, _ = json.Marshal(meta)
				case artifact:
					raw = []byte(data)
				default:
					t.Fatal("unexpected request")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw))}, nil
			})
			pkg, e := c.Component(t.Context(), key, name, 1024)
			if e != nil {
				t.Fatal(e)
			}
			if e = c.Download(t.Context(), pkg, io.Discard); e != nil {
				t.Fatal(e)
			}
			for _, bad := range []string{content + "x", strings.ToUpper(content), content[1:]} {
				data = bad
				if c.Download(t.Context(), pkg, io.Discard) == nil {
					t.Fatal("accepted corrupt package")
				}
			}
			if edition == "community" {
				meta["assets"] = []object{entry, entry}
			} else {
				meta["version"] = "1.2.4"
			}
			if _, e = c.Component(t.Context(), key, name, 1024); e == nil {
				t.Fatal("wrong manifest accepted")
			}
			write("update-channel.json", `{"nexus_base":"https://example.test/not-repository"}`)
			if _, e = Open(root, version); e == nil {
				t.Fatal("invalid channel accepted")
			}
		})
	}
}
