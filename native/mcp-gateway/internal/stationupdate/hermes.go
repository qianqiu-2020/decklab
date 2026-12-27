package stationupdate

import (
	"archive/tar"
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/strictjson"
)

const maxImage = 8 << 30

var (
	hermesTag   = regexp.MustCompile("^decklab/hermes-agent:[0-9a-f]{12}$")
	imageConfig = regexp.MustCompile("^(blobs/sha256/[0-9a-f]{64}|[0-9a-f]{64}\\.json)$")
	errImage    = errors.New("Hermes 离线镜像的配置、标签或摘要无效")
	errDocker   = errors.New("无法连接 Docker Linux 引擎，请检查运行状态与当前账号权限")
)

type imageIdentity struct{ config, manifest, arch string }

func (id imageIdentity) matches(value string) bool {
	return value != "" && (id.config == value || id.manifest == value)
}
func imageID(value string) bool {
	return strings.HasPrefix(value, "sha256:") && digestPattern.MatchString(strings.TrimPrefix(value, "sha256:"))
}
func single(v any) object {
	list, _ := v.([]any)
	if len(list) != 1 {
		return nil
	}
	value, _ := list[0].(object)
	return value
}

// The Docker and OCI views of an export must bind the same single name
// to the same configuration, including when containerd reads the index.
func imageIdentityOf(src io.Reader, name string) (imageIdentity, error) {
	var id imageIdentity
	if !hermesTag.MatchString(name) {
		return id, errImage
	}
	reader := bufio.NewReader(src)
	var stream io.Reader = reader
	head, _ := reader.Peek(3)
	if len(head) == 3 && head[0] == 0x1f && head[1] == 0x8b {
		gz, e := gzip.NewReader(reader)
		if e != nil {
			return id, errImage
		}
		defer gz.Close()
		stream = gz
	} else if string(head) == "BZh" {
		stream = bzip2.NewReader(reader)
	}
	t := tar.NewReader(io.LimitReader(stream, maxImage+(16<<20)))
	members := map[string][]byte{}
	var total, cached int64
	for i := 0; ; i++ {
		h, e := t.Next()
		if e == io.EOF {
			break
		}
		if e != nil || i >= 4096 || h.Size > maxImage-total {
			return id, errImage
		}
		total += h.Size
		key := h.Name
		if key != "manifest.json" && key != "repositories" && key != "index.json" && (!imageConfig.MatchString(key) || h.Size > 1<<20) {
			continue
		}
		if _, ok := members[key]; ok || h.Typeflag != tar.TypeReg || h.Size > 1<<20 || cached+h.Size > 16<<20 {
			return id, errImage
		}
		cached += h.Size
		data, e := io.ReadAll(t)
		if e != nil || int64(len(data)) != h.Size {
			return id, errImage
		}
		members[key] = data
	}
	doc, e := strictjson.Decode(members["manifest.json"])
	if e != nil {
		return id, errImage
	}
	m := single(doc)
	tags, _ := m["RepoTags"].([]any)
	config := get(m, "Config")
	if len(tags) != 1 || tags[0] != name || !imageConfig.MatchString(config) {
		return id, errImage
	}
	hash := digest(members[config])
	c := decode(members[config])
	if hash != strings.TrimSuffix(path.Base(config), ".json") || c["os"] != "linux" || c["architecture"] != "amd64" && c["architecture"] != "arm64" {
		return id, errImage
	}
	id.config, id.arch = "sha256:"+hash, get(c, "architecture")
	repo, tag, _ := strings.Cut(name, ":")
	if raw, ok := members["repositories"]; ok {
		repos := decode(raw)
		values := child(repos, repo)
		if len(repos) != 1 || len(values) != 1 || values[tag] == nil {
			return id, errImage
		}
	}
	if raw, ok := members["index.json"]; ok {
		entry := single(decode(raw)["manifests"])
		labels := child(entry, "annotations")
		target, reference := get(labels, "io.containerd.image.name"), get(labels, "org.opencontainers.image.ref.name")
		if target != name && target != "docker.io/"+name || reference != tag && reference != name && reference != "docker.io/"+name {
			return id, errImage
		}
		id.manifest = get(entry, "digest")
		if !imageID(id.manifest) {
			return id, errImage
		}
		blob := members["blobs/sha256/"+id.manifest[7:]]
		if "sha256:"+digest(blob) != id.manifest || child(decode(blob), "config")["digest"] != id.config {
			return id, errImage
		}
	}
	return id, nil
}
func dockerBinary() string {
	if file, e := exec.LookPath("docker"); e == nil && filepath.IsAbs(file) {
		return file
	}
	// A Terminal launched from Finder can have a minimal PATH. Prefer the
	// operator's configured command, then the standard Mac app locations.
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		for _, root := range []string{home, "/"} {
			if filepath.IsAbs(root) {
				if file, e := exec.LookPath(filepath.Join(root, "Applications/Docker.app/Contents/Resources/bin/docker")); e == nil {
					return file
				}
			}
		}
	}
	if runtime.GOOS == "windows" {
		for _, item := range [][2]string{{"ProgramFiles", "Rancher Desktop/resources/resources/win32/bin/docker.exe"}, {"LOCALAPPDATA", "Programs/Rancher Desktop/resources/resources/win32/bin/docker.exe"}, {"ProgramFiles", "Docker/Docker/resources/bin/docker.exe"}, {"LOCALAPPDATA", "Programs/DockerDesktop/resources/bin/docker.exe"}} {
			p := filepath.Join(os.Getenv(item[0]), item[1])
			if filepath.IsAbs(p) && regular(p) {
				return p
			}
		}
	}
	return ""
}

type dockerCommand func(io.Reader, ...string) (string, error)

func dockerClient(ctx context.Context, path string) dockerCommand {
	return func(input io.Reader, args ...string) (string, error) {
		duration := 15 * time.Second
		if input != nil {
			duration = 30 * time.Minute
		}
		run, cancel := context.WithTimeout(ctx, duration)
		defer cancel()
		cmd := exec.CommandContext(run, path, args...)
		cmd.Stdin = input
		b, e := cmd.Output()
		if e != nil {
			var failure *exec.ExitError
			if len(args) > 1 && args[1] == "inspect" && errors.As(e, &failure) {
				msg := strings.ToLower(string(failure.Stderr))
				if strings.Contains(msg, "no such image") || strings.Contains(msg, "no such object") {
					return "", nil
				}
			}
			return "", errDocker
		}
		return strings.TrimSpace(string(b)), nil
	}
}
func loadImage(src io.ReadSeeker, name string, run dockerCommand) (string, error) {
	id, e := imageIdentityOf(src, name)
	if e != nil {
		return "", e
	}
	if _, e = src.Seek(0, io.SeekStart); e != nil {
		return "", errImage
	}
	kind, e := run(nil, "info", "--format", "{{.OSType}}")
	if e != nil || kind != "linux" {
		return "", errDocker
	}
	arch, e := run(nil, "info", "--format", "{{.Architecture}}")
	if e != nil {
		return "", e
	}
	switch arch {
	case "x86_64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	}
	if arch != id.arch {
		return "", errors.New("Hermes 镜像架构与 Docker Linux 引擎不同")
	}
	inspect := func() (string, error) {
		observed, e := run(nil, "image", "inspect", "--format", "{{.Id}}", name)
		if e != nil || observed != "" && !imageID(observed) {
			return "", errDocker
		}
		return observed, nil
	}
	observed, e := inspect()
	if e != nil {
		return "", e
	}
	if id.matches(observed) {
		return id.config, nil
	}
	if observed != "" {
		return "", errors.New("同名 Hermes 镜像已有不同内容，请核对镜像来源")
	}
	if _, e = run(src, "image", "load"); e != nil {
		return "", e
	}
	if observed, e = inspect(); e != nil || !id.matches(observed) {
		return "", errors.New("Docker 载入后的镜像编号与归档不符")
	}
	return id.config, nil
}
func (s *Service) hermes(ctx context.Context, archive, sha string) (string, error) {
	name := get(installationRecord(s.Root), "hermes_image")
	if !hermesTag.MatchString(name) {
		return "", errors.New("当前安装不含 Hermes 镜像标识")
	}
	cli := dockerBinary()
	if cli == "" {
		return "", errDocker
	}
	src, e := verified(archive, sha, s.temporary, maxImage)
	if e != nil {
		return "", e
	}
	defer discard(src)
	return loadImage(src, name, dockerClient(ctx, cli))
}
