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
func Run(args []string, installation, base string, required map[string]bool, reload func(context.Context) (object, error)) error {
	if len(args) == 0 {
		return errInput
	}
	role := args[0]
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		switch role {
		case "update":
			fmt.Println("update [VERSION | --install-titanx | (--desktop-archive | --titanx-archive | --hermes-image) FILE --sha256 DIGEST]")
			return nil
		case "update-web":
			fmt.Println("update-web (--status | --rollback | --version VERSION | --archive ZIP --sha256 DIGEST | --verify-archive ZIP --sha256 DIGEST --installation ROOT)")
			return nil
		}
	}
	worker := role == "update-worker" || role == "update-interrupted"
	if worker {
		if len(args) != 1 || runtime.GOOS != "linux" || !privileged() {
			return errInput
		}
		installation = linuxRoot
	}
	s := New(installation, base, "", required)
	s.reload = reload
	ctx := context.Background()
	if role == "update-interrupted" {
		return s.interrupted()
	}
	if s.setupErr != nil && !(s.checkOnly != nil && role == "update" && len(args) == 1) {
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
	case "update-web":
		return s.webCLI(ctx, args[1:], os.Stdout)
	default:
		return errInput
	}
}
func options(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return f
}
func (s *Service) cli(ctx context.Context, args []string, out io.Writer) error {
	flags := options("update")
	desktop := flags.String("desktop-archive", "", "")
	titanx := flags.String("titanx-archive", "", "")
	hermes := flags.String("hermes-image", "", "")
	installTitanX := flags.Bool("install-titanx", false, "")
	sha := flags.String("sha256", "", "")
	if flags.Parse(args) != nil || flags.NArg() > 1 {
		return errInput
	}
	if flags.NFlag() == 0 && flags.NArg() == 0 {
		result, e := s.Check(ctx, false, false)
		if e != nil {
			return e
		}
		delete(result, "local_install")
		return json.NewEncoder(out).Encode(result)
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
func (s *Service) webCLI(ctx context.Context, args []string, out io.Writer) error {
	flags := options("update-web")
	status := flags.Bool("status", false, "")
	rollback := flags.Bool("rollback", false, "")
	version := flags.String("version", "", "")
	archive := flags.String("archive", "", "")
	sha := flags.String("sha256", "", "")
	target := flags.String("rollback-version", "", "")
	token := flags.String("rollback-token", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return errInput
	}
	if !s.WebSupported() {
		return errInstallation
	}
	if *status && flags.NFlag() == 1 {
		m, e := s.assets.selection()
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(m)
	}
	if s.Platform == "linux" && !privileged() {
		return errUnavailable
	}
	req := request{kind: "web", version: *version}
	switch {
	case *rollback:
		if flags.NFlag() != 1 && (flags.NFlag() != 3 || !stationrelease.ValidVersion(*target) || !digestPattern.MatchString(*token)) {
			return errInput
		}
		req = request{kind: "web-rollback", version: *target, token: *token}
	case *archive != "":
		if !digestPattern.MatchString(*sha) || flags.NFlag() != 2 {
			return errInput
		}
	case flags.NFlag() != 1 || !stationrelease.ValidVersion(*version):
		return errInput
	}
	if s.Platform == "windows" && req.version != "" {
		if e := s.install(ctx, req, func() {}); e != nil {
			return e
		}
		state, e := s.assets.selection()
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(object{"active": state["active"], "web_version": req.version})
	}
	chosen, e := s.activateWeb(ctx, req, *archive, *sha, func() error { return nil })
	if e != nil {
		return e
	}
	result := object{"active": chosen.key()}
	if chosen != nil {
		result["web_version"] = chosen.version
	}
	return json.NewEncoder(out).Encode(result)
}
