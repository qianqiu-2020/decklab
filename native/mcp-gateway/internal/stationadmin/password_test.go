//go:build decklab_registry_slice

package stationadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
)

func passwordFixture(t *testing.T) (command, string, string) {
	t.Helper()
	base, runtimeDir := t.TempDir(), t.TempDir()
	t.Setenv("DECKLAB_BASE", base)
	t.Setenv("DECKLAB_AUTH_TOKEN", "")
	for _, variable := range []string{"HARDWARE", "DESKTOP", "FLASH", "PROFILES", "AGENT_TOKENS_FILE"} {
		t.Setenv("DECKLAB_"+variable, "")
	}
	agent := strings.Repeat("fixture-", 5)
	agentPath := filepath.Join(base, "agents.json")
	write(t, agentPath, string(stationconfig.Canonical(object{"runner": agent})))
	record := object{"version": 1, "environment": object{
		"BASE": runtimeDir, "PORT": "9123", "AUTH_TOKEN": "fixture-original-password", "AGENT_TOKENS_FILE": agentPath,
	}, "documents": object{"hardware": object{"boards": object{"board": object{"usb_port": "1-2"}}}}}
	write(t, stationconfig.Path(base), string(stationconfig.Canonical(record)))
	return command{action: "reset-password", apply: true}, base, runtimeDir
}

func passwordInput(values ...string) passwordPrompt {
	return func(context.Context, string) ([]byte, error) {
		if len(values) == 0 {
			return nil, context.Canceled
		}
		next := []byte(values[0])
		values = values[1:]
		return next, nil
	}
}

func TestResetPasswordKeepsSettingsAndInvalidatesAdminSession(t *testing.T) {
	c, base, runtimeDir := passwordFixture(t)
	if runtime.GOOS == "linux" {
		// A Web-only maintenance window must leave the collector running.
		collector, err := stationowner.Acquire(runtimeDir)
		if err != nil {
			t.Fatal(err)
		}
		defer collector.Close()
	}
	path := stationconfig.Path(base)
	before, err := stationconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	agentPath := before.Get("AGENT_TOKENS_FILE")
	agentData := read(t, agentPath)
	store, err := stationaccess.Open(t.Context(), filepath.Join(runtimeDir, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	old := before.Get("AUTH_TOKEN")
	session, err := store.OpenAdmin(t.Context(), old)
	if err != nil || !store.Admin(t.Context(), session, old) {
		t.Fatal("failed to open original session")
	}
	next := strings.Repeat("新", 12)
	result, err := c.resetPassword(t.Context(), passwordInput(next, next))
	if err != nil || result["applied"] != true {
		t.Fatal("reset failed", err)
	}
	receipt, _ := json.Marshal(result)
	for _, secret := range []string{old, next, session} {
		if bytes.Contains(receipt, []byte(secret)) {
			t.Fatal("secret in receipt")
		}
	}
	after, err := stationconfig.Load(path)
	if err != nil || after.Get("AUTH_TOKEN") != next || store.Admin(t.Context(), session, after.Get("AUTH_TOKEN")) {
		t.Fatal("new password not active or previous session accepted")
	}
	stationconfig.ObjectAt(before.Saved, "environment")["AUTH_TOKEN"] = next
	if !reflect.DeepEqual(before.Saved, after.Saved) || read(t, agentPath) != agentData {
		t.Fatal("unrelated settings changed")
	}
	if _, err := os.Stat(stationconfig.Path(runtimeDir)); !os.IsNotExist(err) {
		t.Fatal("created settings under relocated runtime")
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("unsafe settings permissions")
	}
}

func TestResetPasswordFailureLeavesOriginalIntact(t *testing.T) {
	c, base, _ := passwordFixture(t)
	path := stationconfig.Path(base)
	original := read(t, path)
	valid, same, agent := "fixture-new-password", "fixture-original-password", strings.Repeat("fixture-", 5)
	for _, inputs := range [][]string{
		nil, {valid}, {valid, "mismatched"}, {"short"}, {strings.Repeat(" ", 20)},
		{valid + "\n"}, {strings.Repeat("a", 257)}, {valid + "\xff"}, {same, same}, {agent, agent},
	} {
		result, err := c.resetPassword(t.Context(), passwordInput(inputs...))
		if err == nil || result != nil || read(t, path) != original {
			t.Fatal("invalid input changed password or returned success")
		}
		for _, secret := range []string{valid, same, agent} {
			if strings.Contains(err.Error(), secret) {
				t.Fatal("credential in error")
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.resetPassword(ctx, passwordInput(valid, valid)); !errors.Is(err, context.Canceled) || read(t, path) != original {
		t.Fatal("cancelled reset wrote settings")
	}
}

func TestResetPasswordPreviewAndBusyStation(t *testing.T) {
	c, base, _ := passwordFixture(t)
	path := stationconfig.Path(base)
	original := read(t, path)
	var help bytes.Buffer
	if err := Run(t.Context(), []string{"reset-password", "--help"}, &help); err != nil || !strings.Contains(help.String(), "--apply") {
		t.Fatal("reset help missing")
	}
	const secret = "fixture-do-not-print"
	for _, arg := range []string{secret, "--password=" + secret, "--" + secret, "--apply=" + secret} {
		if err := fail(t, base, "reset-password", arg); strings.Contains(err.Error(), secret) {
			t.Fatal("parser exposed an argument")
		}
	}
	if result := run(t, base, "reset-password"); result["applied"] != false {
		t.Fatal("unexpected preview")
	}
	if _, err := os.Stat(filepath.Join(base, ".web-owner.lock")); !os.IsNotExist(err) {
		t.Fatal("preview acquired Web lock")
	}
	current, err := stationconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockPasswordReset(base, current)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err = c.resetPassword(t.Context(), func(context.Context, string) ([]byte, error) {
		t.Fatal("prompted while Web service was running")
		return nil, nil
	}); !errors.Is(err, errPasswordBusy) || read(t, path) != original {
		t.Fatal("busy service allowed reset")
	}
}

func TestResetPasswordRejectsConcurrentEditAndMissingPassword(t *testing.T) {
	c, base, _ := passwordFixture(t)
	path := stationconfig.Path(base)
	proposed := strings.Replace(read(t, path), "9123", "9133", 1)
	const next = "fixture-new-password"
	if _, err := c.resetPassword(t.Context(), func(context.Context, string) ([]byte, error) {
		write(t, path, proposed)
		return []byte(next), nil
	}); err == nil || read(t, path) != proposed {
		t.Fatal("overwrote concurrent settings edit")
	}
	lock, err := stationowner.AcquireFile(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := c.resetPassword(t.Context(), passwordInput(next, next)); err == nil || read(t, path) != proposed {
		t.Fatal("overwrote locked settings")
	}
	empty := t.TempDir()
	fail(t, empty, "reset-password", "--apply")
	if entries, err := os.ReadDir(empty); err != nil || len(entries) != 0 {
		t.Fatal("reset initialized an unconfigured station")
	}
}

func TestMacResetPasswordMissingLaunchDirectory(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS launch directory guidance")
	}
	base := filepath.Join(t.TempDir(), "missing")
	err := fail(t, base, "reset-password", "--apply")
	if !strings.Contains(err.Error(), "--base") || !strings.Contains(err.Error(), "启动目录") ||
		strings.Contains(err.Error(), "sudo") || strings.Contains(err.Error(), "Ubuntu") {
		t.Fatal("expected macOS launch directory guidance")
	}
	if _, err := os.Lstat(base); !os.IsNotExist(err) {
		t.Fatal("created a missing launch directory during reset")
	}
}

func TestResetPasswordServiceEnvironmentFallback(t *testing.T) {
	c, _, _ := passwordFixture(t)
	c.base = t.TempDir()
	path := stationconfig.Path(c.base)
	const old = "fixture-launch-password"
	const next = "fixture-fresh-password"
	agent := strings.Repeat("worker-fixture-", 3)
	agentPath := filepath.Join(c.base, "service-tokens.json")
	write(t, agentPath, string(stationconfig.Canonical(object{"fixture": agent})))
	defaults := map[string]string{"AUTH_TOKEN": old, "AGENT_TOKENS_FILE": agentPath}
	for _, rejected := range []string{old, agent} {
		if _, err := c.replacePassword(t.Context(), passwordInput(rejected, rejected), defaults); err == nil {
			t.Fatal("accepted existing service credential")
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed reset created settings")
	}
	if _, err := c.replacePassword(t.Context(), passwordInput(next, next), defaults); err != nil {
		t.Fatal(err)
	}
	saved, err := stationconfig.Saved(path)
	if err != nil || !reflect.DeepEqual(stationconfig.ObjectAt(saved, "environment"), object{"AUTH_TOKEN": next}) {
		t.Fatal("service environment copied to disk or new credential missing")
	}
	if _, err := c.replacePassword(t.Context(), passwordInput(next, next), defaults); err == nil {
		t.Fatal("ignored saved password in favor of launch environment")
	}
}
