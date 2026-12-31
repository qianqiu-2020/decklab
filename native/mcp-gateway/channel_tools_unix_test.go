//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcli"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationweb"
)

func channelBackend(t *testing.T, handler http.Handler) *stationweb.Link {
	t.Helper()
	dir, err := os.MkdirTemp("", "dl-ext-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "api")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: handler}
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(listener) }()
	t.Cleanup(func() { srv.Close(); <-done })
	link, err := stationweb.Unix(sock)
	if err != nil {
		t.Fatal(err)
	}
	return link
}

func TestExtensionChannelNativeMCP(t *testing.T) {
	// A non-demo proxy with a private fake collector; no plugin or device.
	dir := t.TempDir()
	type obj = map[string]any
	type seen struct {
		client, actor string
		body          obj
	}
	reports := make(chan seen, 20)
	link := channelBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data obj
		if r.URL.Path != "/api/channels" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil ||
			r.Header.Get("Authorization") != "" || r.Header.Get("X-DeckLab-Channel-Agent") != "1" ||
			data["actor"] != r.Header.Get("X-DeckLab-Actor") {
			t.Error("bad native scope", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		reports <- seen{r.Header.Get("X-DeckLab-Client-Id"), r.Header.Get("X-DeckLab-Actor"), data}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(obj{"channels": []obj{{"id": "sample", "protocol": "test"}}})
	}))
	store, err := stationaccess.Open(t.Context(), filepath.Join(dir, "access"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	owner := stationagent.NewID()
	node := stationagent.NewID()
	allow := func(n, serial string) bool { return n == node && serial == "sample-board" }
	start := func() func(string, string, obj, bool) string {
		cat, err := nativeCatalog("mcp-catalog.json")
		if err != nil {
			t.Fatal(err)
		}
		web, err := nativeWeb(stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: dir, PublicOrigin: "https://example.test", Allowed: allow}, cat)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(web.CloseAgent)
		return checkedMCP(t, web, owner, stationagent.NewID())
	}
	invoke := start()
	var adminClient string
	for _, tc := range []struct {
		scope, role string
		enabled     bool
	}{
		{"owner", "", true}, {"all", "maintainer", true}, {"device", "maintainer", true},
		{"all", "operator", false}, {"device", "observer", false}, {"connection", "maintainer", false},
		{"device", "", false}, {"all", "", false},
	} {
		token, actor := owner, "web"
		if tc.scope != "owner" {
			var grant stationaccess.Grant
			token, grant, err = store.Issue(t.Context(), stationaccess.GrantRequest{Scope: tc.scope, Role: tc.role, Serial: "sample-board", Connection: "sample-connection", Key: "port"})
			if err != nil {
				t.Fatal(err)
			}
			actor = grant.Actor
		}
		var listing struct {
			Result struct{ Tools []struct{ Name string } }
		}
		if json.Unmarshal([]byte(invoke(token, "", nil, true)), &listing) != nil {
			t.Fatal("invalid tool listing")
		}
		count := 0
		for _, tool := range listing.Result.Tools {
			if stationapi.ChannelTool(tool.Name) {
				count++
			}
		}
		if tc.enabled && count != 6 || !tc.enabled && count != 0 {
			t.Fatalf("%s:%s has %d tools", tc.scope, tc.role, count)
		}
		invoke(token, "list_channels", obj{}, tc.enabled)
		if tc.enabled {
			select {
			case got := <-reports:
				if got.actor != actor || !strings.HasPrefix(got.client, "mcpc-") || got.body["action"] != "list" ||
					(tc.scope == "device") != (got.body["serial"] == "sample-board") {
					t.Fatal("incorrect actor or scope", tc.scope, got)
				}
				if tc.scope == "owner" {
					adminClient = got.client
				} else if got.client == adminClient {
					t.Error("agent sharing owner session")
				}
			default:
				t.Fatal("missing collector request")
			}
		}
		if tc.scope == "device" && tc.enabled {
			invoke(token, "list_channels", obj{"serial": "other"}, false)
		}
		if len(reports) != 0 {
			t.Fatal("unauthorized or repeated request")
		}
	}
	// Center-issued grants are also marked device:maintainer. The Web
	// gateway must distinguish them before selecting the MCP catalog.
	for _, allocation := range []string{"", stationagent.NewID()} {
		ttl := int64(900)
		ticket := &stationaccess.Ticket{
			Maintenance: stationaccess.Maintenance{Node: node, Purpose: "mcp", Allocation: allocation, Resource: "board", Connection: "first"},
			Nonce:       stationagent.NewID(), Expires: time.Now().Unix() + 120, Serial: "sample-board",
		}
		token, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Role: "maintainer", Serial: ticket.Serial, Fleet: ticket, TTL: &ttl})
		if err != nil {
			t.Fatal(err)
		}
		var listing struct {
			Result struct{ Tools []struct{ Name string } }
		}
		if json.Unmarshal([]byte(invoke(token, "", nil, true)), &listing) != nil || len(listing.Result.Tools) == 0 {
			t.Fatal("missing fleet tool listing")
		}
		for _, tool := range listing.Result.Tools {
			if stationapi.ChannelTool(tool.Name) {
				t.Fatal("extension available to center-issued grant")
			}
		}
		invoke(token, "list_channels", obj{}, false)
		if len(reports) != 0 {
			t.Fatal("center-issued grant reached a local extension")
		}
	}
	// Recreate the Web handler with a new marker; the original request
	// remains addressable under the same grant after the restart.
	start()(owner, "list_channels", obj{}, true)
	select {
	case got := <-reports:
		if got.client != adminClient {
			t.Fatal("web restart changed extension receipt owner")
		}
	default:
		t.Fatal("missing request after restart")
	}
}

func registerChannelBoard(t *testing.T, base, serial string) {
	t.Helper()
	db, err := stationdb.OpenRegistry(t.Context(), filepath.Join(base, "registry.sqlite3"), stationdb.AuditPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	registry, err := stationtask.ConnectLocal(t.Context(), db.DB, base, db.WriteAudit, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	info, _ := json.Marshal(map[string]any{"serial": serial, "identity_status": "confirmed"})
	if _, err := registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "bind", Serial: serial, Info: info}); err != nil {
		t.Fatal(err)
	}
}

// Exercise discovery, request receipts and resource arbitration through both
// clients. Only the example subprocess is started, with no USB path. Never
// start the collector's scan loop or use the workstation's data directory.
func TestExtensionChannelNativeDriver(t *testing.T) {
	type obj = map[string]any
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(base, "channel-probe")
	if out, err := exec.Command("go", "build", "-o", bin, "./examples/channel-probe").CombinedOutput(); err != nil {
		t.Fatalf("build simulated driver: %v %s", err, out)
	}
	if err := os.Chmod(bin, 0755); err != nil {
		t.Fatal(err)
	}
	spec := func(protocol string, allow bool) obj {
		return obj{"id": "probe-" + protocol, "label": "Probe", "type": "debug", "protocol": protocol,
			"resource": "probe-1", "mode": "exclusive", "binding": "standalone", "board_policy": "independent",
			"display": "station", "allow_agent": allow, "argv": []string{bin, "-protocol", protocol},
			"actions": []obj{{"id": "status", "label": "Status"}}}
	}
	hidden := spec("rsp", false)
	hidden["id"], hidden["resource"] = "probe-hidden", "probe-2"
	hidden["argv"] = []string{bin, "-resource", "probe-2", "-protocol", "rsp"}
	const serial = "FIXTURE-ALPHA"
	registerChannelBoard(t, base, serial)
	bound := spec("rsp", true)
	bound["id"], bound["resource"], bound["display"], bound["binding"] = "probe-bound", "probe-3", "device", "auto"
	bound["argv"] = []string{bin, "-resource", "probe-3", "-protocol", "rsp", "-serial", serial}
	manifest := filepath.Join(base, "channels.json")
	raw, err := json.Marshal(obj{"version": 1, "channels": []obj{spec("rsp", true), spec("cmsis-dap", true), hidden, bound}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, raw, 0600); err != nil {
		t.Fatal(err)
	}
	collector, err := stationcore.Open(t.Context(), stationcore.Options{Base: base, Directory: t.TempDir(), ChannelPlugins: manifest})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := collector.Close(); err != nil {
			t.Error(err)
		}
	})
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	owner := stationagent.NewID()
	cat, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	backend := channelBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A board can be registered without a serial console. Do not let
		// any unexpected device lookup inspect the host USB tree.
		if r.URL.Path != "/api/channels" {
			t.Error("unexpected collector path", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		collector.ServeHTTP(w, r)
	}))
	web, err := nativeWeb(stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: backend, StaticRoot: base, PublicOrigin: "https://example.test"}, cat)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(web.CloseAgent)
	invoke := checkedMCP(t, web, owner, stationagent.NewID())
	mcpAs := func(token, name string, args obj) obj {
		t.Helper()
		var reply struct {
			Result struct{ StructuredContent obj }
		}
		if json.Unmarshal([]byte(invoke(token, name, args, true)), &reply) != nil || reply.Result.StructuredContent == nil {
			t.Fatal("missing MCP receipt", name)
		}
		return reply.Result.StructuredContent
	}
	mcp := func(name string, args obj) obj { return mcpAs(owner, name, args) }
	host := httptest.NewServer(web)
	t.Cleanup(host.Close)
	cli := func(want int, args ...string) obj {
		t.Helper()
		var buf, diag bytes.Buffer
		code := stationcli.Run(t.Context(), append([]string{"--url", host.URL, "--token", owner, "--actor", "sample"}, args...), nil, &buf, &diag)
		var result obj
		if code != want || json.Unmarshal(buf.Bytes(), &result) != nil {
			t.Fatalf("CLI %s code=%d %s %s", args[0], code, buf.String(), diag.String())
		}
		return result
	}
	list := mcp("list_channels", obj{})
	rows, _ := list["channels"].([]any)
	if len(rows) != 3 || list["can_manage"] != false {
		t.Fatal("unexpected extension inventory", list)
	}
	byID := map[string]obj{}
	for _, raw := range rows {
		row := raw.(obj)
		if row["state"] != "available" || row["generation"] != "g1" {
			t.Fatal("channel not available", row)
		}
		byID[row["id"].(string)] = row
	}
	rsp, dap := byID["probe-rsp"], byID["probe-cmsis-dap"]
	if rsp == nil || dap == nil {
		t.Fatal("protocol aliases missing")
	}
	open := obj{"channel": rsp["id"], "revision": rsp["revision"], "generation": rsp["generation"], "request_id": "mcp-open-1"}
	opened := mcp("open_channel", open)
	sid, _ := opened["session_id"].(string)
	if opened["state"] != "completed" || sid == "" || mcp("open_channel", open)["session_id"] != sid {
		t.Fatal("lost duplicate open receipt", opened)
	}
	if got := cli(1, "channel-request", "--request-id", "mcp-open-1"); got["status"] != float64(404) {
		t.Fatal("CLI could read MCP receipt", got)
	}
	if got := cli(1, "channel-close", "--session-id", sid, "--request-id", "cli-close-1"); got["status"] != float64(404) {
		t.Fatal("CLI could claim MCP session", got)
	}
	other := []string{"channel-open", "--channel", dap["id"].(string), "--revision", dap["revision"].(string), "--generation", "g1", "--request-id"}
	if got := cli(1, append(other, "cli-open-1")...); got["status"] != float64(423) {
		t.Fatal("protocol alias bypassed reservation", got)
	}
	if got := cli(0, "channel-request", "--request-id", "cli-open-1"); got["state"] != "failed" || got["http_status"] != float64(423) {
		t.Fatal("missing reservation conflict receipt", got)
	}
	args := obj{"session_id": sid, "operation": "status", "request_id": "mcp-call-1"}
	for _, receipt := range []obj{
		mcp("call_channel", args),
		mcp("get_channel_request", obj{"request_id": "mcp-call-1"}),
		mcp("call_channel", args),
	} {
		out, _ := receipt["result"].(obj)
		if receipt["state"] != "completed" || out["simulated"] != true || out["protocol"] != "rsp" || out["calls"] != float64(1) {
			t.Fatal("invalid replay", receipt)
		}
	}
	// Reading the same receipt cannot cause a second execution.
	followUp := mcp("call_channel", obj{"session_id": sid, "operation": "status", "request_id": "mcp-call-2"})
	if result, _ := followUp["result"].(obj); result["calls"] != float64(2) {
		t.Fatal("duplicate execution", followUp)
	}
	mcp("renew_channel", obj{"session_id": sid, "ttl": 60, "request_id": "mcp-renew-1"})
	mcp("close_channel", obj{"session_id": sid, "request_id": "mcp-close-1"})
	second := cli(0, append(other, "cli-open-2")...)
	next := second["session_id"].(string)
	response := cli(0, "channel-call", "--session-id", next, "--operation", "status", "--request-id", "cli-call-1")
	if output, _ := response["result"].(obj); output["protocol"] != "cmsis-dap" || output["calls"] != float64(1) {
		t.Fatal("unexpected CLI driver result", response)
	}
	cli(0, "channel-close", "--session-id", next, "--request-id", "cli-close-2")
	// Device grants have no access to the unrelated standalone probes.
	// Only the opening operation needs the explicit serial. For subsequent
	// actions the server derives and enforces it from the current grant.
	for _, scope := range []string{"device", "all"} {
		grant := stationaccess.GrantRequest{Scope: scope, Role: "maintainer"}
		if scope == "device" {
			grant.Serial = serial
		}
		token, _, err := store.Issue(t.Context(), grant)
		if err != nil {
			t.Fatal(err)
		}
		scoped := mcpAs(token, "list_channels", obj{})
		allowed, _ := scoped["channels"].([]any)
		if len(allowed) != 1 || allowed[0].(obj)["id"] != "probe-bound" || allowed[0].(obj)["serial"] != serial {
			t.Fatal("wrong device visibility", scope, scoped)
		}
		row := allowed[0].(obj)
		invoke(token, "open_channel", open, false)
		invoke(token, "open_channel", obj{"channel": rsp["id"], "revision": rsp["revision"], "generation": "g1", "serial": serial, "request_id": "forged-open"}, false)
		call := obj{"channel": row["id"], "revision": row["revision"], "generation": row["generation"], "serial": serial, "request_id": "board-open-1"}
		session := mcpAs(token, "open_channel", call)
		invoke(owner, "get_channel_request", obj{"request_id": "board-open-1"}, false)
		mcpAs(token, "call_channel", obj{"session_id": session["session_id"], "operation": "status", "request_id": "board-call-1"})
		mcpAs(token, "get_channel_request", obj{"request_id": "board-call-1"})
		mcpAs(token, "close_channel", obj{"session_id": session["session_id"], "request_id": "board-close-1"})
	}
}
