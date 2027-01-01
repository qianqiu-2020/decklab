//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationvisual"
	"decklab/mcp-gateway/internal/stationweb"
)

// Exercise the published schema, both authorized roles and the Web bridge.
// Only the collector is simulated. No board, login or model is contacted.
func TestInitialUserNativeMCP(t *testing.T) {
	for _, mode := range []string{"embedded", "worker"} {
		for _, role := range []string{"owner", "board", "all", "board-auto"} {
			t.Run(mode+"/"+role, func(t *testing.T) { testInitialUserNative(t, mode == "worker", role) })
		}
	}
}

func testInitialUserNative(t *testing.T, split bool, role string) {
	type object = map[string]any
	automatic := role == "board-auto"
	if automatic {
		role = "board"
	}
	const serial = "DEMO-BOARD"
	const connection = "current"
	const boot = "01234567-89ab-cdef-0123-456789abcdef"
	// Keep both socket paths below Darwin's limit even with a long TMPDIR.
	base, err := os.MkdirTemp("", "iu-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	builtin := `{"gui_checks":[{"id":"PANEL","title":"Panel","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"},{"id":"GUI-25","title":"Login","steps":"Sign in","assertion":"Desktop","session":"login","desktop":"interact","login_action":"sign-in"}]}`
	if err := os.WriteFile(filepath.Join(base, "visual-cases.json"), []byte(builtin), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner, run, fixture := stationagent.NewID(), stationagent.NewID(), stationagent.NewID()
	var proof object
	var claims, submits, releases, revocations atomic.Int32
	var setupID atomic.Value
	setupID.Store(run)
	collector := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send := func(v object) {
			if e := json.NewEncoder(w).Encode(v); e != nil {
				t.Error(e)
			}
		}
		if r.URL.Path == "/api/devices" {
			send(object{"devices": []object{{"key": "demo", "serial": serial, "connection_id": connection, "alive": true, "info": object{"serial": serial}}}})
			return
		}
		var d object
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&d) != nil {
			t.Error("unexpected collector read", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		if r.URL.Path == "/api/agent-revoke" {
			revocations.Add(1)
			send(object{"actor": d["actor"], "revocation_generation": d["revocation_generation"], "sessions_closed": true})
			return
		}
		if !strings.HasPrefix(r.Header.Get("X-DeckLab-Actor"), "shared-agent/") || r.Header.Get("X-DeckLab-Actor") != d["actor"] || d["serial"] != serial || d["connection_id"] != connection {
			t.Error("missing temporary grant or attachment", r.URL.Path)
		}
		if r.URL.Path != "/api/input-claim" {
			lease, _ := d["execution_lease"].(object)
			if lease["token"] != proof["token"] {
				t.Error("missing original lease")
			}
		}
		result := object{"ok": true}
		switch r.URL.Path {
		case "/api/input-claim":
			claim := claims.Add(1)
			proof = object{"id": stationagent.NewID(), "generation": claim, "token": stationagent.NewID()}
			result["execution_lease"] = proof
		case "/api/input-renew":
			result["execution_lease"] = proof
		case "/api/input-release":
			releases.Add(1)
			result["input_owner"] = nil
			result["released_lease"] = object{"id": proof["id"], "generation": proof["generation"], "serial": serial}
		case "/api/task-start":
			if !automatic || d["kind"] != "adb-command" {
				t.Error("unexpected command")
			}
			// A fresh installation, followed by another boot before sign-in.
			stdout := boot + "\nb true\n"
			if claims.Load() == 2 {
				stdout = "11234567-89ab-cdef-0123-456789abcdef\n1001\n" + `{"data":[["/org/freedesktop/Accounts/User1001"]]}` + "\n"
			}
			result["task"] = object{"request_id": d["request_id"], "id": stationagent.NewID(), "state": "completed", "outcome": "acknowledged",
				"result": object{"cleanup_confirmed": true, "adb_receipt": object{"exit_code": 0, "stdout": stdout}}}
		case "/api/desktop/reserved-open":
			if automatic {
				setupID.Store(r.Header.Get("X-DeckLab-Initial-User"))
			}
			run := setupID.Load().(string)
			if len(run) != 32 {
				t.Error("missing first-user run")
			}
			if r.Header.Get("X-DeckLab-Initial-User") != run || r.Header.Get("X-DeckLab-Desktop-Maintainer") != "1" || d["initial_setup"] != true || d["auto_usb"] != true || d["initial_run_id"] != run {
				t.Error("wrong setup entry")
			}
			result["session"] = object{"serial": serial, "id": d["sid"], "login_stage": "initial", "connection_id": connection, "provider": "rdp", "transport": "usb", "auto_usb": true, "boot_id": boot}
		case "/api/desktop/reserved-initial-user":
			run := setupID.Load().(string)
			if r.Header.Get("X-DeckLab-Initial-User") != run || r.Header.Get("X-DeckLab-Connection") != connection || d["run_id"] != run || d["boot_id"] != boot ||
				(d["phase"] == "submit") != (d["secret"] == stationvisual.TestUser) || (d["phase"] == "prepare") != (d["username"] == stationvisual.TestUser) {
				t.Error("wrong private phase or scope")
			}
			result["run_id"], result["boot_id"], result["phase"] = run, boot, d["phase"]
			switch d["phase"] {
			case "prepare":
				result["status"] = "ready"
			case "submit", "finish":
				result["uid"], result["account_confirmed"], result["administrator_confirmed"] = "1001", true, true
				result["status"], result["wizard_closed"], result["session_state"] = "created", false, "unknown"
				if d["phase"] == "finish" {
					result["status"], result["wizard_closed"], result["session_state"] = "finished", true, "empty"
				} else {
					submits.Add(1)
				}
			default:
				t.Error("unexpected phase")
			}
		case "/api/desktop/reserved-close":
		default:
			t.Error("unexpected board action", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		send(result)
	})
	link, stop := stationweb.DemoLink(t.Context(), collector)
	defer stop()
	cfg := stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: base, PublicOrigin: "https://example.test"}
	options := stationweb.AgentOptions{Base: base, Root: base}
	if split {
		options.Socket = filepath.Join(base, "a.sock")
	}
	if gateway := os.Getenv("DECKLAB_TEST_NATIVE_GATEWAY"); split && gateway != "" {
		runInitialUserAgent(t, gateway, options, collector)
	} else if split {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready, done := make(chan struct{}), make(chan error, 1)
		go func() {
			done <- stationweb.ServeAgent(ctx, options, stationweb.Config{Backend: link}, func() { close(ready) })
		}()
		select {
		case <-ready:
		case err := <-done:
			t.Fatal("private service stopped", err)
		case <-time.After(10 * time.Second):
			t.Fatal("private service did not start")
		}
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
	}
	if err = stationweb.ConfigureAgent(&cfg, options); err != nil {
		t.Fatal(err)
	}
	cat, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	web, err := nativeWeb(cfg, cat)
	if err != nil {
		t.Fatal(err)
	}
	defer web.CloseAgent()
	grant := func(board, role string) string {
		token, _, e := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Serial: board, Role: role})
		if e != nil {
			t.Fatal(e)
		}
		return token
	}
	maintenance, ordinary, other := grant(serial, "maintainer"), grant(serial, ""), grant("DEMO-OTHER", "maintainer")
	operator := grant(serial, "operator")
	starter := owner
	if role == "board" {
		starter = maintenance
	} else if role == "all" {
		starter, _, err = store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
		if err != nil {
			t.Fatal(err)
		}
	}
	invoke := checkedMCP(t, web, owner, fixture)
	// Client-side schema validation happens before /tools/call. An
	// implementation accepting a key missing from tools/list is unusable.
	type schema struct {
		Properties           map[string]*schema
		Items                *schema
		AdditionalProperties json.RawMessage
		Enum                 []any
		Pattern              string
	}
	for _, token := range []string{owner, maintenance, ordinary, operator} {
		var list struct {
			Result struct {
				Tools []struct {
					Name        string
					InputSchema *schema
				}
			}
		}
		if err := json.Unmarshal([]byte(invoke(token, "", nil, true)), &list); err != nil {
			t.Fatal(err)
		}
		declared := map[string]*schema{}
		for _, tool := range list.Result.Tools {
			declared[tool.Name] = tool.InputSchema
		}
		start, account, plan := declared["start_visual_case_run"], declared["get_visual_login_account"], declared["run_test_plan"]
		if token == ordinary || token == operator {
			// Legacy device grants may run ordinary registered cases, but
			// cannot use the account or plan tools, nor create a user.
			if (start != nil) != (token == ordinary) || account != nil || plan != nil {
				t.Fatal("unexpected tools in ordinary catalogue")
			}
			continue
		}
		if start == nil || plan == nil || account == nil {
			t.Fatal("missing privileged tool")
		}
		item := plan.Properties["plan"].Properties["steps"].Items
		if flag := item.Properties["after_flash"]; flag == nil || len(flag.Enum) != 1 || flag.Enum[0] != true {
			t.Fatal("a post-flash check requires an explicit true flag")
		}
		for _, scope := range []*schema{start, account, item} {
			if string(scope.AdditionalProperties) != "false" {
				t.Fatal("schema is not closed")
			}
		}
		if !slices.Contains(start.Properties["stage"].Enum, "initial-user") || slices.Contains(item.Properties["stage"].Enum, "initial-user") ||
			start.Properties["boot_id"] == nil || start.Properties["boot_id"].Pattern == "" || account.Properties["initial_setup_boot_id"] == nil ||
			account.Properties["initial_setup_boot_id"].Pattern != start.Properties["boot_id"].Pattern ||
			item.Properties["initial_user_run_id"] == nil || item.Properties["initial_user_run_id"].Pattern != "^[0-9a-f]{32}$" ||
			account.Properties["initial_user_run_id"] == nil || account.Properties["initial_user_run_id"].Pattern != item.Properties["initial_user_run_id"].Pattern {
			t.Fatal("initial account arguments on the wrong tool or missing from tools/list")
		}
	}
	call := func(token, name string, args object) object {
		t.Helper()
		var reply struct {
			Result struct{ StructuredContent object }
		}
		if e := json.Unmarshal([]byte(invoke(token, name, args, true)), &reply); e != nil || reply.Result.StructuredContent == nil {
			t.Fatal("no public result", name)
		}
		return reply.Result.StructuredContent
	}
	selected := object{"device": "demo", "connection_id": connection}
	input := func(extra object) object { m := maps.Clone(selected); maps.Copy(m, extra); return m }
	save := input(object{"username": "demo", "password": fixture, "allow_mcp": false, "expected_revision": ""})
	saved := call(owner, "save_visual_login_account", save)
	account := call(owner, "get_visual_login_account", selected)
	if account["username"] != stationvisual.TestUser || account["revision"] == saved["revision"] || account["source"] != "titanx" {
		t.Fatal("saved account shadowed fixed user")
	}
	catalog := call(owner, "list_visual_cases", object{})
	for _, c := range []object{catalog, call(maintenance, "list_visual_cases", object{})} {
		if c["initial_user_supported"] != true || c["test_user"] != stationvisual.TestUser {
			t.Fatal("missing fixed test user in the public catalogue")
		}
	}
	// Device-only preflight is possible before the wizard returns a boot
	// ID. Neither read grants permission or submits the account.
	checkAccess := func(token string, allowed bool) {
		t.Helper()
		for _, query := range []object{selected, input(object{"initial_setup_boot_id": boot})} {
			a := call(token, "get_visual_login_account", query)
			if a["can_start_initial_user"] != allowed || a["can_start_login"] != allowed ||
				a["source"] != "titanx" || a["username"] != stationvisual.TestUser ||
				a["allow_mcp"] != true || a["password_saved"] != true || a["revision"] != account["revision"] ||
				query["initial_setup_boot_id"] != nil && (a["initial_setup_run_id"] != "" || a["initial_setup_boot_id"] != boot) {
				t.Fatal("authority or lookup")
			}
		}
	}
	checkAccess(owner, true)
	checkAccess(maintenance, true)
	req := input(object{"stage": "initial-user", "desktop_transport": "usb", "boot_id": boot, "revision": catalog["revision"], "login_account_revision": account["revision"], "run_id": run})
	checkAccess(starter, true)
	stale := maps.Clone(req)
	stale["login_account_revision"] = saved["revision"]
	invoke(starter, "start_visual_case_run", stale, false)
	for _, token := range []string{ordinary, operator, other} {
		invoke(token, "start_visual_case_run", req, false)
	}
	for _, change := range []object{{"camera_test_card": false}, {"case_id": "GUI-25"}, {"initial_user_run_id": run}, {"desktop_transport": "network"}, {"boot_id": "invalid"}, {"connection_id": "replaced"}, {"initial_maintainer": true}, {"actor": "web"}, {"username": "other"}} {
		bad := maps.Clone(req)
		maps.Copy(bad, change)
		invoke(starter, "start_visual_case_run", bad, false)
	}
	if claims.Load() != 0 {
		t.Fatal("denied request reserved board")
	}
	if automatic {
		req = input(object{"run_id": run, "stage": "login", "revision": catalog["revision"]})
	}
	call(starter, "start_visual_case_run", req)
	deadline := time.Now().Add(10 * time.Second)
	var got object
	for time.Now().Before(deadline) {
		got = call(starter, "get_visual_case_run", object{"run_id": run})
		if got["state"] != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if automatic {
		setup, _ := got["test_setup"].(object)
		original := setupID.Load().(string)
		if original == run || setup["run_id"] != original || got["state"] != "failed" || got["lease_released"] != true {
			t.Fatal("changed boot or lost first-user link", got["state"], got["error"])
		}
		created := call(starter, "get_visual_case_run", object{"run_id": original})
		state, _ := created["initial_user"].(object)
		if created["state"] != "completed" || state["login_ready"] != true || created["lease_released"] != true {
			t.Fatal("missing original setup after failed login")
		}
		call(starter, "start_visual_case_run", req)
		if claims.Load() != 2 || submits.Load() != 1 || releases.Load() != 2 {
			t.Fatal("unexpected redispatch or cleanup")
		}
		return
	}
	if got["initial_maintainer"] != nil || got["principal"] != nil || got["initial_uid"] != nil || got["state"] != "completed" || got["boot_id"] != boot || got["lease_released"] != true || got["desktop_cleanup_confirmed"] != true {
		t.Fatal("setup", got["state"], got["error"], claims.Load(), submits.Load(), releases.Load(), revocations.Load())
	}
	// Reopen the run store without the live worker. Both legacy owner runs
	// and delegated runs must retain their original caller and be reusable.
	principal := "web"
	if role != "owner" {
		g, err := store.Lookup(t.Context(), starter, "mcp", nil)
		if err != nil || g.Actor == "web" || g.Actor == "" {
			t.Fatal("missing real identity")
		}
		principal = g.Actor
	}
	var reopened stationvisual.Service
	reopened.Init(base, base, false)
	found, err := reopened.InitialRun(serial, boot)
	if err != nil || found != run {
		t.Fatal("lost original run on reopen")
	}
	recalled, err := reopened.Status(found, principal, serial)
	state, _ := recalled["initial_user"].(object)
	if err != nil || state["login_ready"] != true || state["submission_started"] != true || recalled["initial_maintainer"] != nil {
		t.Fatal("lost original caller, submission or login readiness")
	}
	if actual, err := reopened.InitialUserBoot(recalled["board"].(object), run, account["revision"].(string)); err != nil || actual != boot {
		t.Fatal("reopened run cannot be reused")
	}
	if m := call(grant(serial, "maintainer"), "get_visual_case_run", object{"run_id": run}); m["state"] != "completed" {
		t.Fatal("missing maintenance read")
	}
	invoke(other, "get_visual_case_run", object{"run_id": run}, false)
	prior := call(maintenance, "get_visual_login_account", input(object{"initial_setup_boot_id": boot}))
	if prior["initial_setup_run_id"] != run || prior["can_start_initial_user"] != false {
		t.Fatal("lost recovery")
	}
	check := input(object{"initial_user_run_id": run})
	call(maintenance, "get_visual_login_account", check)
	a := call(starter, "get_visual_login_account", check)
	if a["initial_user_boot_id"] != boot || a["can_start_initial_user"] != false || a["can_start_login"] != true {
		t.Fatal("invalid reuse")
	}
	invoke(ordinary, "get_visual_login_account", check, false)
	invoke(other, "get_visual_login_account", check, false)
	invoke(owner, "get_visual_login_account", input(object{"initial_user_run_id": run, "initial_setup_boot_id": boot}), false)
	step := object{"kind": "visual", "stage": "login-desktop", "case_id": "PANEL", "catalogue_revision": catalog["revision"], "desktop_transport": "usb", "initial_user_run_id": run}
	preview := input(object{"action": "preview", "plan": object{"name": "Reuse", "steps": []object{step}}})
	for _, token := range []string{owner, starter} {
		steps, _ := call(token, "run_test_plan", preview)["steps"].([]any)
		if len(steps) != 1 || steps[0].(object)["initial_user_run_id"] != run {
			t.Fatal("preview lost origin")
		}
	}
	invoke(ordinary, "run_test_plan", preview, false)
	invoke(other, "run_test_plan", preview, false)
	step["initial_user_run_id"] = stationagent.NewID()
	invoke(maintenance, "run_test_plan", preview, false)
	call(starter, "start_visual_case_run", req)
	req["run_id"] = stationagent.NewID()
	invoke(starter, "start_visual_case_run", req, false)
	invoke(owner, "start_visual_case_run", req, false)
	// The manual account is separate from this installation.
	save["password"], save["expected_revision"] = stationagent.NewID(), saved["revision"]
	call(owner, "save_visual_login_account", save)
	step["initial_user_run_id"] = run
	for _, token := range []string{owner, maintenance} {
		call(token, "get_visual_login_account", check)
		call(token, "run_test_plan", preview)
	}
	var temporaryGrants int32
	if role == "owner" {
		temporaryGrants = 1
	}
	if claims.Load() != 1 || submits.Load() != 1 || releases.Load() != 1 || revocations.Load() != temporaryGrants {
		t.Fatal("unexpected redispatch or cleanup")
	}
}

// Exercise the installed station-agent command when the packaged gateway
// is available. Both sockets and all settings belong to this test.
func runInitialUserAgent(t *testing.T, gateway string, o stationweb.AgentOptions, collector http.Handler) {
	t.Helper()
	socket := filepath.Join(o.Base, "c.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: collector, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if e := server.Serve(listener); e != nil && e != http.ErrServerClosed {
			t.Error(e)
		}
	}()
	t.Cleanup(func() { server.Close() })
	cmd := exec.Command(gateway, "station-agent", "--base", o.Base, "--static", o.Root, "--socket", o.Socket)
	cmd.Env = []string{"HOME=" + o.Base, "DECKLAB_SOCKET=" + socket}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("packaged agent did not stop")
		}
	})
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if c, e := net.DialTimeout("unix", o.Socket, time.Second); e == nil {
			c.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("packaged agent did not start")
}
