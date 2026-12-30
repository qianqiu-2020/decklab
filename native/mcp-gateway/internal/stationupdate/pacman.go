package stationupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationrelease"
)

const (
	pacmanCommand = "/usr/bin/pacman"
	archRecipe    = "/usr/share/decklab/arch/build.sh"
)

// Arch reuses the checksummed complete Linux download from the installed
// release channel. Packaging happens before the admission gate.
// Only pacman writes to the live workstation.
func (s *Service) installPacman(ctx context.Context, req request, p packages, mark func() error, online bool) error {
	if !s.pacman || s.Platform != "linux" || s.thin || req.kind != "" || req.prepare && !online ||
		!stationrelease.Newer(req.version, s.releaseVersion()) ||
		p.main.Name != filename("linux", "", req.version) || p.source == nil || s.internalEdition != p.source.Internal() {
		return errVersion
	}
	name, edition := "decklab", "community"
	if s.internalEdition {
		name, edition = "decklab-internal", "internal"
	}
	checkVersion := func(version string) error {
		installed, err := s.run(ctx, pacmanCommand, "-Q", name)
		if err != nil || installed != name+" "+version+"-1" {
			return errVersion
		}
		return nil
	}
	if err := checkVersion(s.Version); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(s.temporary, "decklab-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path, err := s.downloadPackage(ctx, dir, p, p.main, online)
	if err != nil {
		return err
	}
	if req.prepare {
		return s.savePrepared(dir, []artifact{p.main})
	}
	// pacman reads the currently installed hook, not the incoming one.
	if !regular(filepath.Join(s.Root, "..", "..", "share", "libalpm", "hooks", "90-decklab-idle.hook")) {
		return errors.New("缺少 Arch Linux 工位占用检查，请先修复当前安装")
	}
	if _, err = s.run(ctx, "/usr/bin/bash", archRecipe, path, dir, req.version, edition); err != nil {
		return err
	}
	pkg := filepath.Join(dir, name+"-"+req.version+"-1-x86_64.pkg.tar.zst")
	// Do not silently upgrade any other packages on a rolling distribution.
	plan, err := s.run(ctx, pacmanCommand, "-Up", "--noconfirm", "--print-format", "%n %v %a", pkg)
	if err != nil || plan != name+" "+req.version+"-1 x86_64" {
		return errors.New("请先在 Arch Linux 上更新系统依赖，再升级工位")
	}
	if err = mark(); err != nil {
		return err
	}
	// The installed PreTransaction hook holds the collector lease while
	// stopping services for both manual pacman and Web/CLI transactions.
	if _, err = s.run(ctx, pacmanCommand, "-U", "--noconfirm", pkg); err != nil {
		return err
	}
	if err = checkVersion(req.version); err != nil {
		return err
	}
	// A failed post-install scriptlet does not necessarily fail pacman.
	for _, unit := range []string{"decklab-collector.service", "decklab-agent-runner.service", "decklab.service"} {
		if _, err = s.run(ctx, "/usr/bin/systemctl", "is-active", "--quiet", unit); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) pacmanGuard(ctx context.Context) error {
	const systemctl = "/usr/bin/systemctl"
	state, err := s.run(ctx, systemctl, "show", "decklab-collector.service", "-p", "ActiveState", "--value")
	if err != nil {
		return err
	}
	switch state {
	case "active":
		gate, err := s.lease(ctx)
		if err != nil {
			return err
		}
		defer gate.Close()
	case "inactive", "failed":
		if !s.agentIdle(ctx, agentSocket) {
			return errBusy
		}
	default:
		return errBusy
	}
	units := []string{"stop", "decklab.service", "decklab-agent-runner.service", "decklab-collector.service"}
	if regular(filepath.Join(s.Root, "..", "systemd", "system", "decklab-titanx.service")) {
		units = append(units, "decklab-titanx-boards.path", "decklab-titanx-boards.service", "decklab-titanx.service")
	}
	_, err = s.run(ctx, systemctl, units...)
	return err
}
