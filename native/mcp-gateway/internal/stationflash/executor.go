package stationflash

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
	"decklab/mcp-gateway/internal/usbstat"
)

type Document = map[string]any
type EventSink func(Document) error
type Execute func(context.Context, string, Document, EventSink) (Document, error)

type Failure struct {
	Status         int
	Code, Message  string
	CleanupUnknown bool
	Outcome        Document
	DiagnosticID   string
	boundary       string
	exitStatus     *int
	notStarted     bool // set only when the local OS refused to start a worker
}

func (f *Failure) Error() string { return f.Message }

func badStream() error {
	return &Failure{Status: 502, Message: "flashing executor returned an invalid event stream"}
}

var safeCode = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,99}$`)

func allowed(v any, profile bool) bool {
	switch x := v.(type) {
	case Document:
		for k, t := range x {
			switch strings.ReplaceAll(strings.ToLower(k), "-", "_") {
			case "password", "ssh_password", "token", "authorization", "cookie", "client_secret", "private_key":
				return false
			case "path", "argv", "prepare", "download_device", "source_path", "workspace":
				if profile {
					return false
				}
			}
			if !allowed(t, profile) {
				return false
			}
		}
	case []any:
		for _, t := range x {
			if !allowed(t, profile) {
				return false
			}
		}
	}
	return true
}

func readEvents(src io.Reader, operation string, report EventSink) (Document, error) {
	lines := bufio.NewReaderSize(src, 256<<10)
	var result Document
	total := 0
	for {
		raw, e := lines.ReadSlice('\n')
		total += len(raw)
		if total > 64<<20 || e != nil && e != io.EOF || !utf8.Valid(raw) {
			return nil, badStream()
		}
		if e == io.EOF && len(raw) == 0 {
			break
		}
		v, err := strictjson.Decode(raw)
		event, ok := v.(Document)
		if err != nil || !ok || result != nil || !allowed(event, false) {
			return nil, badStream()
		}
		key, _ := event["event"].(string)
		switch key {
		case "result":
			result, _ = event["result"].(Document)
			if result == nil {
				return nil, badStream()
			}
			continue
		case "error":
			// An executor diagnostic may contain host paths or arbitrary USB
			// text. Only a reviewed code is suitable for a public receipt.
			failure := &Failure{Status: 502, Message: "flashing executor reported failure"}
			failure.Outcome, _ = event["result"].(Document)
			if code, _ := event["code"].(string); safeCode.MatchString(code) {
				failure.Code = code
			}
			failure.diagnostic(operation, event["message"])
			return nil, failure
		case "progress", "phase", "command", "command-limit", "loader-material", "firmware-skipped", "usb-link", "ddr-training":
		case "sequence-step":
			if operation != "fastboot-sequence" {
				return nil, badStream()
			}
		default:
			return nil, badStream()
		}
		if report != nil {
			if err := report(event); err != nil {
				return nil, err
			}
		}
	}
	if result == nil {
		return nil, &Failure{Status: 502, Code: "host-process-no-result", Message: "flashing executor exited without a result"}
	}
	return result, nil
}

// Executor starts only the administrator-selected program. A caller supplies
// a typed request, never a command line, environment or working directory.
func Executor(program, base string) Execute {
	if !filepath.IsAbs(program) || !filepath.IsAbs(base) {
		return nil
	}
	info, err := os.Stat(program)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return func(ctx context.Context, operation string, q Document, report EventSink) (Document, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, e := json.Marshal(q)
		if e != nil || len(raw) > 8<<20 {
			return nil, &Failure{Status: 413, Message: "invalid or oversized flash request"}
		}
		dir := filepath.Join(base, "requests")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		if stat, e := os.Lstat(dir); e != nil || !stat.IsDir() {
			return nil, errors.New("flash request directory is unavailable")
		}
		file, e := os.CreateTemp(dir, "flash-*.json")
		if e != nil {
			return nil, e
		}
		defer os.Remove(file.Name())
		defer os.Remove(file.Name() + ".skip-verification")
		_, e = file.Write(raw)
		if err := file.Close(); e == nil {
			e = err
		}
		if e != nil {
			return nil, e
		}
		if signal, _ := ctx.Value(verificationKey{}).(*Verification); operation == "execute" && signal != nil {
			detach, err := signal.attach(file.Name() + ".skip-verification")
			if err != nil {
				return nil, err
			}
			defer detach()
		}
		cmd := exec.Command(program, operation, "--request", file.Name())
		if err := stationowner.InheritTask(ctx, cmd); err != nil {
			return nil, &Failure{Status: 503, notStarted: true, Code: "host-process-start-failed", Message: "could not secure the flashing executor"}
		}
		return recorded(ctx, program, operation, q, report, func(sink EventSink) (Document, error) {
			return runProgram(ctx, cmd, func(r io.Reader) (Document, error) { return readEvents(r, operation, sink) })
		})
	}
}

type Capabilities func(context.Context) map[string]bool

func sameExecutor(old, current os.FileInfo) bool {
	return os.SameFile(old, current) && old.ModTime() == current.ModTime() && old.Size() == current.Size()
}

// Recheck the executable identity when a new package is installed while
// the collector remains live. Do not cache a failed or cancelled query.
func Features(program, bundleRoot string) Capabilities {
	var mu sync.Mutex
	var previous os.FileInfo
	var flags map[string]bool
	return func(ctx context.Context) map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		info, e := os.Stat(program)
		if e != nil || !filepath.IsAbs(program) || !info.Mode().IsRegular() {
			return nil
		}
		if previous != nil && sameExecutor(previous, info) {
			return flags
		}
		deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		result, e := runProgram(deadline, exec.Command(program, "--capabilities"), func(src io.Reader) (Document, error) {
			b, e := io.ReadAll(io.LimitReader(src, 65537))
			if e != nil || len(b) > 65536 {
				return nil, badStream()
			}
			v, e := strictjson.Decode(b)
			obj, ok := v.(Document)
			if !ok || e != nil {
				return nil, badStream()
			}
			return obj, nil
		})
		if e != nil {
			return nil
		}
		if _, declared := result["stream_flash_v2"]; !declared && legacyStreamV2(bundleRoot, program, info) {
			result["stream_flash_v2"] = true
		}
		previous, flags = info, map[string]bool{}
		for _, key := range []string{"ram_boot", "ram_boot_k1", "ram_boot_k3_stock", "k3_usb_speed", "k1_disk_inventory", "k1_disk_write", "k1_stream_nor", "eeprom_identity", "eeprom_identity_read", "removable_media", "stream_flash_v2", "custom_fastboot_sequence"} {
			flags[key] = result[key] == true
		}
		return flags
	}
}

func runProgram(ctx context.Context, cmd *exec.Cmd, read func(io.Reader) (Document, error)) (Document, error) {
	// Restrict inheritance to loader and platform settings needed by
	// the bundled executors. Do not pass agent or service credentials.
	cmd.Env = []string{}
	for _, name := range []string{"PATH", "HOME", "TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL", "SystemRoot", "WINDIR", "USERPROFILE", "LD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	if runtime.GOOS == "darwin" && filepath.Base(cmd.Path) == "decklab-flash" && len(cmd.Args) == 4 && cmd.Args[2] == "--request" {
		defer usbstat.Attach(cmd)()
	}
	r, w, e := os.Pipe()
	if e != nil {
		return nil, e
	}
	defer r.Close()
	cmd.Stdout = w
	if err := ctx.Err(); err != nil {
		w.Close()
		return nil, err
	}
	stop, e := startGroup(cmd)
	w.Close()
	if e != nil {
		return nil, &Failure{Status: 503, notStarted: true, Code: "host-process-start-failed", Message: "could not start the flashing executor"}
	}
	// Reap the root even if a descendant holds the output FD. Only
	// acknowledge completion after the owned group has stopped.
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	interrupted := make(chan struct{})
	var exit error
	var cleaned bool
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		terminated := false
		select {
		case exit = <-done:
			terminated = true
		case <-interrupted:
		case <-ctx.Done():
		}
		cleaned = stop()
		if !terminated {
			_ = cmd.Process.Kill()
			exit = <-done
		}
		// Only bound the remaining drain time on a failed cleanup. A
		// healthy consumer may still be saving buffered audit events.
		if !cleaned {
			_ = r.SetReadDeadline(time.Now().Add(time.Second))
		}
	}()
	result, readErr := read(r)
	if readErr != nil {
		close(interrupted)
	}
	<-joined
	if !cleaned {
		return nil, &Failure{Status: 503, Message: "flashing process cleanup could not be confirmed", CleanupUnknown: true, Outcome: result}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var failed *Failure
	noResult := errors.As(readErr, &failed) && failed.Code == "host-process-no-result"
	if readErr != nil && (!noResult || exit == nil || cmd.ProcessState.ExitCode() <= 0) {
		return nil, readErr
	}
	if exit != nil {
		status := cmd.ProcessState.ExitCode()
		return nil, &Failure{Status: 502, Code: "host-process-exit", exitStatus: &status, Message: "flashing executor exited unsuccessfully", Outcome: result}
	}
	return result, nil
}
