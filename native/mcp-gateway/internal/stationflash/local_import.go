package stationflash

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
)

//go:embed import.sha256
var importDigests string

// The filter enforces 1280 MiB itself. Leave additional headroom for
// extraction, the collector and other activity on the workstation.
const importHeadroom = 3 << 30

func importProgram(directory string) string {
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH + "/"
	for _, name := range []string{"decklab-import" + suffix, "decklab-rapidgzip" + suffix} {
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 ||
			(runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
			return ""
		}
		digest := executorDigest(path, info)
		if digest == "" || !strings.Contains("\n"+importDigests, "\n"+digest+"  "+platform+name+"\n") {
			return ""
		}
	}
	return filepath.Join(directory, "decklab-import"+suffix)
}

// SupportsRapidGzip checks the installed programs against the same platform
// pins as an import. Free memory and a busy decoder only affect a single run.
func SupportsRapidGzip(bundled string) bool {
	return filepath.IsAbs(bundled) && importProgram(filepath.Dir(bundled)) != ""
}

// LocalImporter is only used for an opt-in, uncached, local preparation.
// Never queue extra decoders or send a second request after an import began.
func LocalImporter(bundled, base string, normal Execute) Execute {
	if normal == nil || !filepath.IsAbs(bundled) {
		return nil
	}
	return localImporter(normal, func() Execute {
		if !importMemoryAvailable() {
			return nil
		}
		return Executor(importProgram(filepath.Dir(bundled)), base)
	})
}

func localImporter(normal Execute, available func() Execute) Execute {
	var busy atomic.Bool
	return func(ctx context.Context, op string, q Document, event EventSink) (Document, error) {
		if op != "prepare-image" || !strings.HasSuffix(strings.ToLower(str(sub(q, "artifact"), "name")), ".tar.gz") ||
			!busy.CompareAndSwap(false, true) {
			return normal(ctx, op, q, event)
		}
		defer busy.Store(false)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if run := available(); run != nil {
			result, err := run(ctx, op, q, event)
			var f *Failure
			if !errors.As(err, &f) || !f.notStarted {
				return result, err
			}
		}
		return normal(ctx, op, q, event)
	}
}
