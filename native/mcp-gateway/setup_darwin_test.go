//go:build decklab_registry_slice

package main

import (
	"strings"
	"testing"
)

func TestMacTopLevelHelp(t *testing.T) {
	// Help must work before the user has chosen a station data directory.
	t.Setenv("HOME", "")
	for _, args := range [][]string{nil, {"--help"}, {"-h"}, {"help"}} {
		var output strings.Builder
		handled, err := platformCommand(args, &output)
		if !handled || err != nil {
			t.Errorf("%q: handled=%t, err=%v", args, handled, err)
			continue
		}
		for _, want := range []string{
			"./decklab demo --port 0", "./decklab start --open", "./decklabctl --help",
			"预览包仅支持前台", "仅完整包", "./decklab install --open --confirm",
			"~/Applications/DeckLab Station", "./decklab service status", "README.md",
		} {
			if !strings.Contains(output.String(), want) {
				t.Errorf("%q: missing %q in %q", args, want, output.String())
			}
		}
	}
}

func TestMacHelpKeepsUnknownCommands(t *testing.T) {
	for _, args := range [][]string{{"typo"}, {"--help", "extra"}, {"help", "extra"}, {"-h", "extra"}, {"typo", "--help"}} {
		var output strings.Builder
		handled, err := platformCommand(args, &output)
		if handled || err != nil || output.Len() != 0 {
			t.Fatalf("%q: handled=%t, err=%v, output=%q", args, handled, err, output.String())
		}
	}
}
