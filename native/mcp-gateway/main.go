// Command decklab-mcp-gateway dispatches the collector's native helpers and the HTTP MCP gateway.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"decklab/mcp-gateway/internal/stationcli"

	"decklab/mcp-gateway/internal/stationentry"
)

// Platform-only installation commands do not change the collector's inputs.
var stationWebCommand, stationCollectorCommand, stationAgentCommand, stationTitanXCommand func([]string) error
var stationBackendCommand, stationAdminCommand, stationUpdateCommand, stationDemoCommand func([]string) error
var platformCommand func([]string, io.Writer) (bool, error)

func run() error {
	if len(os.Args) > 1 && os.Args[1] == "station-backend" && stationBackendCommand != nil {
		return stationBackendCommand(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "demo" && stationDemoCommand != nil {
		return stationDemoCommand(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "station-collector" && stationCollectorCommand != nil {
		return stationCollectorCommand(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "station-agent" && stationAgentCommand != nil {
		return stationAgentCommand(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "station-web" && stationWebCommand != nil {
		return stationWebCommand(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "station-titanx" && stationTitanXCommand != nil {
		return stationTitanXCommand(os.Args[2:])
	}
	if len(os.Args) > 1 && (os.Args[1] == "admin" || os.Args[1] == "station-admin") && stationAdminCommand != nil {
		return stationAdminCommand(os.Args[2:])
	}
	if platformCommand != nil {
		if handled, err := platformCommand(os.Args[1:], os.Stdout); handled {
			return err
		}
	}
	if len(os.Args) > 1 && stationUpdateCommand != nil {
		switch os.Args[1] {
		case "update", "update-web", "update-worker", "update-interrupted":
			return stationUpdateCommand(os.Args[1:])
		}
	}
	if handled, err := stationentry.Run(os.Args[1:], os.Stdin, os.Stdout); handled {
		return err
	}
	return runWeb()
}

// Older installations still set SERIALD_* in their service environment.
// An explicitly set variable (including an empty one) always takes priority.
func adoptEnvironment() {
	for _, item := range os.Environ() {
		key, value, ok := strings.Cut(item, "=")
		if !ok || !strings.HasPrefix(key, "SERIALD_") {
			continue
		}
		key = "DECKLAB_" + strings.TrimPrefix(key, "SERIALD_")
		if _, set := os.LookupEnv(key); !set {
			_ = os.Setenv(key, value)
		}
	}
}

func main() {
	adoptEnvironment()
	if len(os.Args) > 1 && os.Args[1] == "station-cli" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		exit := stationcli.Run(ctx, os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
		stop()
		os.Exit(exit)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var registryFailure interface{ RegistryExitCode() int }
		if errors.As(err, &registryFailure) {
			os.Exit(registryFailure.RegistryExitCode())
		}
		os.Exit(1)
	}
}
