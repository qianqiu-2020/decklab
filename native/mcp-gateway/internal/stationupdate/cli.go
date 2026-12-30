package stationupdate

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"

	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/stationtitanx"
)

// Run is called before starting a station. Privileged socket workers never
// derive installation paths, commands or package locations from the request.
func Run(args []string, installation, base string) error {
	if len(args) == 0 {
		return errInput
	}
	role := args[0]
	if role == "update" && len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		fmt.Println("update [VERSION | --install-titanx | (--desktop-archive | --titanx-archive | --hermes-image) FILE --sha256 DIGEST]")
		return nil
	}
	guard := role == "update" && len(args) == 2 && args[1] == "--pacman-guard"
	worker := role == "update-worker" || role == "update-interrupted"
	if guard {
		if runtime.GOOS != "linux" || !privileged() {
			return errInput
		}
		installation = linuxRoot
	} else if worker {
		if len(args) != 1 || runtime.GOOS != "linux" || !privileged() {
			return errInput
		}
		installation = linuxRoot
	} else if role != "update" {
		return errInput
	}
	s := New(installation, base, "")
	ctx := context.Background()
	if guard {
		if !s.pacman {
			return errInstallation
		}
		if _, err := os.Stat("/run/systemd/system"); os.IsNotExist(err) {
			return nil
		}
		return s.pacmanGuard(ctx)
	}
	if role == "update-interrupted" {
		return s.interrupted()
	}
	if s.setupErr != nil {
		return s.setupErr
	}
	switch role {
	case "update-worker":
		c, e := net.FileConn(os.Stdin)
		if e != nil {
			return errInput
		}
		if _, ok := c.(*net.UnixConn); !ok {
			c.Close()
			return errInput
		}
		// Keep fd 0 occupied and disconnected from the socket for package tools.
		if e = quietInput(); e != nil {
			c.Close()
			return e
		}
		return s.serve(ctx, c)
	case "update":
		return s.cli(ctx, args[1:], os.Stdout)
	default:
		return errInput
	}
}
func (s *Service) cli(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	desktop := flags.String("desktop-archive", "", "")
	titanx := flags.String("titanx-archive", "", "")
	hermes := flags.String("hermes-image", "", "")
	installTitanX := flags.Bool("install-titanx", false, "")
	sha := flags.String("sha256", "", "")
	if flags.Parse(args) != nil || flags.NArg() > 1 {
		return errInput
	}
	if flags.NFlag() == 0 && flags.NArg() == 0 {
		result, e := s.Check(ctx, false)
		if e != nil {
			return e
		}
		delete(result, "local_install")
		return json.NewEncoder(out).Encode(result)
	}
	if s.localBase != "" && flags.NFlag() != 0 {
		return errComponent
	}
	if *sha != "" {
		hash := strings.ToLower(*sha)
		if flags.NArg() != 0 || flags.NFlag() != 2 || !digestPattern.MatchString(hash) {
			return errInput
		}
		if *hermes != "" {
			id, e := s.hermes(ctx, *hermes, hash)
			if e == nil {
				fmt.Fprintln(out, "Hermes 镜像已就绪", id)
			}
			return e
		}
		if s.Platform != "windows" {
			return errInput
		}
		switch {
		case *desktop != "":
			return s.desktopArchive(*desktop, hash)
		case *titanx != "":
			return stationtitanx.InstallWindows(*titanx, s.Root, s.Version, hash)
		default:
			return errInput
		}
	}
	if s.Platform == "linux" && !privileged() {
		return errUnavailable
	}
	r := request{version: flags.Arg(0)}
	if *installTitanX && flags.NArg() == 0 && flags.NFlag() == 1 {
		r = request{kind: "titanx", version: s.Version}
		if s.Installed("titanx") {
			fmt.Fprintln(out, "TitanX 组件已安装")
			return nil
		}
	} else if flags.NFlag() != 0 || !stationrelease.ValidVersion(r.version) {
		return errInput
	}
	return s.installPackages(ctx, r, func() error { return nil }, false)
}
