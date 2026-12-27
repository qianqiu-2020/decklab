package stationupdate

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestUpdateHermesImageBinding(t *testing.T) {
	for arch, host := range map[string]string{"amd64": "x86_64", "arm64": "aarch64"} {
		t.Run(arch, func(t *testing.T) { testHermesImage(t, arch, host) })
	}
}
func testHermesImage(t *testing.T, arch, host string) {
	name := "decklab/hermes-agent:123456789abc"
	config, _ := json.Marshal(object{"os": "linux", "architecture": arch})
	hash := digest(config)
	fixture := func(tag string) *bytes.Reader {
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		add := func(key string, data []byte) {
			if e := w.WriteHeader(&tar.Header{Name: key, Mode: 0600, Size: int64(len(data))}); e != nil {
				t.Fatal(e)
			}
			if _, e := w.Write(data); e != nil {
				t.Fatal(e)
			}
		}
		add(hash+".json", config)
		m, _ := json.Marshal([]object{{"Config": hash + ".json", "RepoTags": []string{tag}}})
		add("manifest.json", m)
		blob, _ := json.Marshal(object{"config": object{"digest": "sha256:" + hash}})
		add("blobs/sha256/"+digest(blob), blob)
		index, _ := json.Marshal(object{"manifests": []object{{"annotations": object{"io.containerd.image.name": name, "org.opencontainers.image.ref.name": "123456789abc"}, "digest": "sha256:" + digest(blob)}}})
		add("index.json", index)
		if e := w.Close(); e != nil {
			t.Fatal(e)
		}
		return bytes.NewReader(buf.Bytes())
	}
	observed := ""
	calls := 0
	fake := func(input io.Reader, args ...string) (string, error) {
		switch args[0] + " " + args[1] {
		case "info --format":
			if args[2] == "{{.OSType}}" {
				return "linux", nil
			}
			return host, nil
		case "image inspect":
			return observed, nil
		case "image load":
			calls++
			if n, e := io.Copy(io.Discard, input); e != nil || n == 0 {
				t.Fatal("lost image stream")
			}
			observed = "sha256:" + hash
			return "", nil
		default:
			t.Fatal("unexpected command")
			return "", errDocker
		}
	}
	for range 2 {
		if id, e := loadImage(fixture(name), name, fake); e != nil || id != "sha256:"+hash {
			t.Fatal(id, e)
		}
	}
	observed = "sha256:" + strings.Repeat("b", 64)
	if _, e := loadImage(fixture(name), name, fake); e == nil {
		t.Fatal("overwrote different image")
	}
	if _, e := loadImage(fixture(name+"1"), name, fake); e == nil {
		t.Fatal("wrong tag")
	}
	if calls != 1 {
		t.Fatal("image reloaded")
	}
}
