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

// The x64 filter enforces 1280 MiB itself. Leave additional headroom for
// extraction, the collector and other activity on the workstation.
const importHeadroom = 3 << 30
const importPlatform = runtime.GOOS + "-" + runtime.GOARCH
const pipelinePlatform = "darwin-arm64"

func importProgram(bundled string) string {
	if !filepath.IsAbs(bundled) {
		return ""
	}
	return pinnedImporter(filepath.Dir(bundled), importPlatform, importDigests)
}

func pinnedImporter(directory, platform, pins string) string {
	suffix := ""
	if strings.HasPrefix(platform, "windows-") {
		suffix = ".exe"
	}
	programs := []string{"decklab-import" + suffix}
	// The Apple silicon importer overlaps verification with extraction.
	// It decodes with pgzip in-process and has no external filter.
	if platform != pipelinePlatform {
		programs = append(programs, "decklab-rapidgzip"+suffix)
	}
	for _, name := range programs {
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 8<<20 ||
			(runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
			return ""
		}
		digest := executorDigest(path, info)
		if digest == "" || !strings.Contains("\n"+pins, "\n"+digest+"  "+platform+"/"+name+"\n") {
			return ""
		}
	}
	return filepath.Join(directory, programs[0])
}

// SupportsRapidGzip checks the installed programs against the same platform
// pins as an import. Free memory and a busy decoder only affect a single run.
func SupportsRapidGzip(bundled string) bool {
	return importPlatform != pipelinePlatform && importProgram(bundled) != ""
}

func SupportsImportPipeline(bundled string) bool {
	return importPlatform == pipelinePlatform && importProgram(bundled) != ""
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
		return Executor(importProgram(bundled), base)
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
