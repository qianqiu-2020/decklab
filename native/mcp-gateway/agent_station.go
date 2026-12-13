//go:build decklab_registry_slice

package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"decklab/mcp-gateway/internal/stationupdate"
	"decklab/mcp-gateway/internal/stationweb"
)

func init() { stationAgentCommand = runStationAgent }
func runStationAgent(args []string) error {
	if len(args) > 0 && args[0] == "idle" {
		if len(args) == 3 {
			if pid, err := strconv.Atoi(args[2]); err == nil && stationupdate.CheckAgentIdle(args[1], pid) {
				return nil
			}
		}
		return errors.New("station agent is active or unavailable")
	}
	flags := flag.NewFlagSet("station-agent", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	base := flags.String("base", os.Getenv("DECKLAB_BASE"), "station data directory")
	root := flags.String("static", os.Getenv("DECKLAB_STATIC"), "installation root")
	socket := flags.String("socket", "", "private agent socket")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *base == "" || *root == "" || *socket == "" {
		return errors.New("invalid station-agent options")
	}
	cfg, err := stationweb.ReadConfig(*base, *root, false)
	if err != nil {
		return errors.New("unable to load station agent settings")
	}
	if cfg.Settings.Saved("BASE") {
		*base = cfg.Settings.Environment()["BASE"]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return stationweb.ServeAgent(ctx, stationweb.AgentOptions{Base: *base, Root: *root, Socket: *socket}, cfg, nil)
}
