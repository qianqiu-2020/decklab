//go:build linux || darwin

package stationram

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Run prepares an offline payload from a single pinned archive. Do not load
// station settings or derive executable search paths from the input image.
func Run(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("prepare-ramboot", flag.ContinueOnError)
	model := flags.String("board-model", "", "exact board model")
	ram := flags.Int64("ram-bytes", 0, "usable memory in bytes")
	output := flags.String("output", "", "new output directory")
	assets := flags.String("assets", "", "installation or source root containing ramboot/")
	expected := flags.String("expected-sha256", "", "required input archive digest")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 1 || *output == "" || *model == "" || *ram <= 0 {
		return errors.New("usage: prepare-ramboot --board-model MODEL --ram-bytes SIZE --output DIRECTORY ARCHIVE")
	}
	if *assets == "" {
		exe, e := os.Executable()
		if e != nil {
			return e
		}
		*assets = filepath.Dir(exe)
	}
	root, e := filepath.Abs(*assets)
	if e != nil {
		return e
	}
	destination, e := filepath.Abs(*output)
	if e != nil {
		return e
	}
	input := flags.Arg(0)
	info, e := os.Lstat(input)
	if e != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("input must be a nonempty regular archive")
	}
	f, e := os.OpenFile(input, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	if current, e := f.Stat(); e != nil || !os.SameFile(info, current) {
		return errors.New("input archive changed")
	}
	if *model != K1Model && *model != K3Model {
		return errors.New("unsupported board model")
	}
	if *ram < 4*gib || *ram > 128*gib {
		return errors.New("invalid RAM capacity")
	}
	if _, e = os.Lstat(destination); !os.IsNotExist(e) {
		return errors.New("RAM output directory already exists")
	}
	sum := *expected
	if sum == "" {
		sum, e = digest(ctx, io.NewSectionReader(f, 0, info.Size()))
		if e != nil {
			return e
		}
	} else if _, e = hex.DecodeString(sum); e != nil || len(sum) != 64 {
		return errors.New("invalid input digest")
	}
	receipt, e := Prepare(ctx, root, f, filepath.Base(input), sum, *model, *ram, destination)
	if e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(receipt)
}
