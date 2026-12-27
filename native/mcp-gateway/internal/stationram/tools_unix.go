//go:build linux || darwin

package stationram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type builder struct {
	ctx                   context.Context
	dir, assets, toolPath string
	native                *nativeImages
}

const builtInTools = runtime.GOOS == "darwin"

func toolPath(assets string) string {
	const standard = "/usr/sbin:/usr/bin:/sbin:/bin"
	dir := filepath.Join(assets, "ramboot-tools")
	for _, n := range []string{"lz4", "lz4cat"} {
		if _, e := exec.LookPath(filepath.Join(dir, n)); e != nil {
			return standard
		}
	}
	return dir + ":" + standard
}
func Available(assets string) string {
	return available(assets, builtInTools)
}
func available(assets string, native bool) string {
	if !native {
		path := toolPath(assets)
		var missing []string
		for _, key := range []string{"debugfs", "fdtget", "fdtput", "gzip", "lsinitramfs", "lz4", "lz4cat", "zstd", "xz"} {
			if findTool(path, key) == "" {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			return "控制机缺少内存启动工具 " + strings.Join(missing, ", ")
		}
	}
	for _, name := range []string{"ramboot-root.sh", "ramboot-buildroot-init.sh"} {
		if s, e := os.Lstat(filepath.Join(assets, "ramboot", name)); e != nil || !s.Mode().IsRegular() || s.Size() == 0 || s.Size() > 1<<20 {
			return "控制机缺少内存启动脚本"
		}
	}
	return ""
}
func findTool(path, name string) string {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if file, e := exec.LookPath(filepath.Join(dir, name)); e == nil {
			return file
		}
	}
	return ""
}

type bounded struct {
	dst  io.Writer
	left int64
	err  error
}

func (b *bounded) Write(p []byte) (int, error) {
	if int64(len(p)) > b.left {
		b.err = errors.New("RAM boot tool output exceeds limit")
		return 0, b.err
	}
	n, err := b.dst.Write(p)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	b.left -= int64(n)
	b.err = err
	return n, err
}

var errToolFailed = errors.New("RAM payload preparation failed")

// Only fixed system tools run, without a shell or inherited credentials. The
// private temporary directory and process group belong to this preparation.
func (b *builder) run(dst io.Writer, limit int64, name string, args ...string) error {
	exe := findTool(b.toolPath, name)
	if exe == "" {
		return fmt.Errorf("%w: missing RAM boot tool %s", errToolFailed, name)
	}
	cmd := exec.CommandContext(b.ctx, exe, args...)
	cmd.Dir = b.dir
	cmd.Env = []string{"LC_ALL=C", "PATH=" + b.toolPath, "TMPDIR=" + b.dir}
	out := &bounded{dst: dst, left: limit}
	cmd.Stdout = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		e := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(e, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return e
	}
	cmd.WaitDelay = 3 * time.Second
	err := cmd.Run()
	if e := b.ctx.Err(); e != nil {
		return e
	}
	// A failed write can also break the child's pipe. Preserve the original
	// error so a full disk or output limit never triggers a compressor retry.
	if out.err != nil {
		return out.err
	}
	if err != nil {
		return fmt.Errorf("%w in %s", errToolFailed, name)
	}
	return nil
}
func (b *builder) read(limit int64, tool string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	if e := b.run(&out, limit, tool, args...); e != nil {
		return nil, e
	}
	return out.Bytes(), nil
}
func (b *builder) p(name string) string { return filepath.Join(b.dir, name) }

var (
	assetName  = regexp.MustCompile(`^[a-zA-Z0-9_.+@-]+$`)
	assetPath  = regexp.MustCompile(`^/[a-zA-Z0-9_./+@-]+$`)
	releaseID  = regexp.MustCompile(`(?m)^ID="?(debian|bianbu|buildroot)"?$`)
	initKernel = regexp.MustCompile(`^initrd\.img-([A-Za-z0-9.+_-]+)$`)
	overlay    = regexp.MustCompile(`(?m)^([A-Za-z0-9_/-]*/overlay\.ko(?:\.zst|\.xz|\.gz)?):[ \t]*$`)
)

func (b *builder) ext(image, src string, limit int64) ([]byte, error) {
	if !assetPath.MatchString(src) || strings.Contains(src, "/../") {
		return nil, errors.New("invalid path in boot partition")
	}
	if b.native != nil {
		vol, err := b.native.open(b.ctx, image)
		if err != nil {
			return nil, err
		}
		return vol.Read(src, limit)
	}
	return b.read(limit, "debugfs", "-R", "cat "+src, image)
}
func (b *builder) files(image, dir string) (map[string]int64, error) {
	if dir != "/" && !assetPath.MatchString(dir) {
		return nil, errors.New("invalid boot directory")
	}
	if b.native != nil {
		vol, err := b.native.open(b.ctx, image)
		if err != nil {
			return nil, err
		}
		files, err := vol.RegularFiles(dir)
		for name := range files {
			if !assetName.MatchString(name) {
				delete(files, name)
			}
		}
		return files, err
	}
	data, e := b.read(8<<20, "debugfs", "-R", "ls -p "+dir, image)
	if e != nil {
		return nil, e
	}
	files := map[string]int64{}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.Split(line, "/")
		if len(parts) != 8 || parts[0] != "" || !strings.HasPrefix(parts[2], "10") || !assetName.MatchString(parts[5]) {
			continue
		}
		size, e := strconv.ParseInt(parts[6], 10, 64)
		if _, dup := files[parts[5]]; dup || e != nil {
			return nil, errors.New("ambiguous file in boot partition")
		}
		files[parts[5]] = size
	}
	return files, nil
}
func (b *builder) osID() (string, error) {
	data, e := b.ext(b.p("rootfs.ext4"), "/usr/lib/os-release", 1<<20)
	if e != nil {
		return "", e
	}
	m := releaseID.FindSubmatch(data)
	if m == nil {
		return "", errors.New("root filesystem does not identify Debian, Bianbu or Buildroot")
	}
	return string(m[1]), nil
}

type assets struct {
	kernel, initrd, config, dtb []byte
	version                     string
}

func (b *builder) bootAssets(root, boot, board string) (*assets, error) {
	dir := "/"
	if root == boot {
		dir = "/boot/"
	}
	files, e := b.files(boot, dir)
	if e != nil {
		return nil, e
	}
	var kernel, version string
	for name := range files {
		match := initKernel.FindStringSubmatch(name)
		if match == nil || files["config-"+match[1]] <= 0 {
			continue
		}
		for _, prefix := range []string{"vmlinuz-", "vmlinux-", "Image-"} {
			if _, ok := files[prefix+match[1]]; ok {
				if kernel != "" {
					return nil, errors.New("ambiguous kernel selection")
				}
				version, kernel = match[1], prefix+match[1]
			}
		}
	}
	if kernel == "" {
		return nil, errors.New("expected one matching kernel, initramfs and kernel config")
	}
	a := &assets{version: version}
	for k, dst := range map[string]*[]byte{kernel: &a.kernel, "initrd.img-" + version: &a.initrd, "config-" + version: &a.config} {
		n := files[k]
		if n <= 0 || n > maxAsset {
			return nil, errors.New("invalid boot asset size")
		}
		*dst, e = b.ext(boot, dir+k, n)
		if e != nil || int64(len(*dst)) != n {
			return nil, errors.New("incomplete boot asset")
		}
	}
	systemd, e := b.ext(root, "/usr/lib/systemd/systemd", maxAsset)
	if e != nil || len(systemd) < 20 || !bytes.HasPrefix(systemd, []byte("\x7fELF\x02\x01")) || string(systemd[18:20]) != "\xf3\000" {
		return nil, errors.New("root filesystem userspace is not RISC-V 64-bit")
	}
	a.dtb, e = b.chooseTree(root, boot, version, board)
	return a, e
}
func (b *builder) module(a *assets, buildroot bool) ([]byte, error) {
	config := strings.Split(string(a.config), "\n")
	for _, key := range []string{"BLK_DEV_LOOP", "EXT4_FS", "BLK_DEV_INITRD"} {
		if !slices.Contains(config, "CONFIG_"+key+"=y") {
			return nil, errors.New("kernel needs built-in initramfs, loop and ext4")
		}
	}
	if slices.Contains(config, "CONFIG_OVERLAY_FS=y") {
		return nil, nil
	}
	if !slices.Contains(config, "CONFIG_OVERLAY_FS=m") {
		return nil, errors.New("kernel lacks overlay filesystem support")
	}
	base := "/usr/lib/modules/"
	if buildroot {
		base = "/lib/modules/"
	}
	base += a.version + "/"
	root := b.p("rootfs.ext4")
	dep, e := b.ext(root, base+"modules.dep", 32<<20)
	if e != nil {
		return nil, e
	}
	match := overlay.FindSubmatch(dep)
	if match == nil {
		return nil, errors.New("expected a dependency-free overlay module for this kernel")
	}
	name := string(match[1])
	module, e := b.ext(root, base+name, maxAsset)
	if e != nil || len(module) == 0 {
		return nil, errors.New("invalid overlay module")
	}
	compressor := map[string]string{".zst": "zstd", ".xz": "xz", ".gz": "gzip"}[filepath.Ext(name)]
	if compressor == "" {
		return module, nil
	}
	if b.native != nil {
		return unpackModule(b.ctx, module, compressor)
	}
	path := b.p(filepath.Base(name))
	if e = os.WriteFile(path, module, 0600); e != nil {
		return nil, e
	}
	expanded, e := b.read(maxAsset, compressor, "-dc", path)
	if e != nil || len(expanded) == 0 {
		return nil, errors.New("invalid compressed overlay module")
	}
	return expanded, nil
}
