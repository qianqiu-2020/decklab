//go:build linux || darwin

package stationowner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func TestTaskOwnerWaitsForLastChild(t *testing.T) {
	const id = "aaaaaaaaaaaaaaaaaaaaaaaa"
	base := t.TempDir()
	ctx, finish := WithTask(t.Context(), base, id)
	var children [2]*exec.Cmd
	var errs [2]error
	var group sync.WaitGroup
	for i := range children {
		group.Go(func() {
			children[i] = exec.Command("/bin/sh", "-c", "read line || :")
			errs[i] = InheritTask(ctx, children[i])
		})
	}
	group.Wait()
	var closeInput []func() error
	for i, child := range children {
		if errs[i] != nil || len(child.ExtraFiles) != 1 || child.ExtraFiles[0] != children[0].ExtraFiles[0] {
			t.Fatal("workers did not share the lock", errs[i])
		}
		pipe, err := child.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = pipe.Close()
			if child.ProcessState == nil {
				_ = child.Wait()
			}
		})
		closeInput = append(closeInput, pipe.Close)
	}
	finish() // relinquish only the parent's handle
	if err := TaskStopped(t.TempDir(), id); err != nil {
		t.Fatal("blocked an unrelated registry", err)
	}
	for i, child := range children {
		if err := TaskStopped(base, id); !errors.Is(err, ErrBusy) {
			t.Fatal("worker still active", i, err)
		}
		_ = closeInput[i]()
		if err := child.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	if err := TaskStopped(base, id); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestTaskOwnerRequiresVerifiableLock(t *testing.T) {
	const id = "bbbbbbbbbbbbbbbbbbbbbbbb"
	base := t.TempDir()
	ctx, finish := WithTask(t.Context(), base, id)
	cmd := new(exec.Cmd)
	if err := InheritTask(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	name := cmd.ExtraFiles[0].Name()
	finish()
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lock not cleaned up", err)
	}
	if err := TaskStopped(filepath.Join(base, "missing"), id); err == nil {
		t.Fatal("lost registry accepted")
	}
	if err := os.Symlink(filepath.Join(base, "missing"), name); err != nil {
		t.Fatal(err)
	}
	ctx, finish = WithTask(t.Context(), base, id)
	defer finish()
	cmd = new(exec.Cmd)
	if err := InheritTask(ctx, cmd); err == nil || len(cmd.ExtraFiles) != 0 || TaskStopped(base, id) == nil {
		t.Fatal("misdirected lock accepted")
	}
	if err := InheritTask(t.Context(), cmd); err != nil || len(cmd.ExtraFiles) != 0 {
		t.Fatal("unscoped command affected", err)
	}
}
