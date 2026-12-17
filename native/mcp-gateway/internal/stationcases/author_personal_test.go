package stationcases

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func authorWorkbench(t *testing.T, p *Platform) Workbench {
	t.Helper()
	w := LocalPaths(t.TempDir())
	if err := os.MkdirAll(w.GUI, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(object{
		"mode": "personal", "api_url": p.origin, "mcp_token": p.token, "agent_key": "example-node", "node_id": "pc-example",
		"slots": object{"3": "SAMPLE", "4": "PAUSED", "5": "REPLACED", "12": "OTHER"}, "paused_slots": []string{"4"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.PersonalPath(), data, 0600); err != nil {
		t.Fatal(err)
	}
	return w
}

func authorPersonalRow() object {
	return object{
		"deviceCode": personalCode, "boardSn": "SAMPLE", "nodeName": "Demo", "model": "Model A", "state": "idle",
		"online": true, "present": true, "scriptVerificationSupported": true, "capabilities": []string{"decklab-pc-shell-v1"},
	}
}

func TestAuthorPersonalDevices(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		if name != "listPersonalDevices" || len(args) != 0 {
			t.Error("unexpected lookup", name)
		}
		return []object{
			{"deviceCode": "pc-example:12", "boardSn": "OTHER", "online": true, "state": "idle"},
			{"deviceCode": "pc-example:4", "boardSn": "PAUSED"},
			{"deviceCode": "pc-example:5", "boardSn": "DIFFERENT"},
			{"deviceCode": "pc-elsewhere:3", "boardSn": "SAMPLE"},
			authorPersonalRow(),
		}
	})
	ctx, w, a := t.Context(), authorWorkbench(t, p), new(Authoring)
	q := url.Values{"action": {"devices"}, "source": {"personal"}}
	out, err := a.Read(ctx, p, w, q)
	rows, _ := out["devices"].([]object)
	if err != nil || out["source"] != "personal" || len(rows) != 2 || out["total"] != int64(2) ||
		out["page_size"] != int64(20) || out["page"] != int64(1) {
		t.Fatal("wrong local device page", out, err)
	}
	if rows[0]["code"] != personalCode || rows[0]["board_sn"] != "SAMPLE" || rows[0]["pc_shell"] != true ||
		rows[0]["available"] != true || rows[0]["reason"] != "" || rows[0]["board_model"] != "Model A" ||
		rows[1]["available"] != false || rows[1]["pc_shell"] != false || !strings.Contains(str(rows[1]["reason"]), "升级") {
		t.Fatal("wrong device or capability", rows)
	}
	scoped := url.Values{"view": {"authoring"}, "action": {"devices"}}
	single, err := a.ByMaintainer(ctx, p, w, "maintainer", "SAMPLE", scoped, nil, nil)
	if err != nil || single["total"] != int64(1) || single["devices"].([]object)[0]["board_sn"] != "SAMPLE" {
		t.Fatalf("single-board page %#v, %v", single, err)
	}
	scoped.Set("source", "room")
	if _, err = a.ByMaintainer(ctx, p, w, "maintainer", "SAMPLE", scoped, nil, nil); err == nil {
		t.Fatal("single-board maintainer can select lab")
	}
	for _, board := range []string{"OTHER", ""} {
		d := object{"action": "submit_script", "target": "pc", "device_code": "auto", "board_sn": board}
		if _, err = a.ByMaintainer(ctx, p, w, "maintainer", "SAMPLE", nil, d, func(object) { t.Fatal("issued PC approval for wrong board") }); err == nil || err.(*Error).Status != 403 {
			t.Fatal("wrong target accepted", board, err)
		}
	}
	q.Set("query", "sample")
	out, err = a.Read(ctx, p, w, q)
	if err != nil || out["total"] != int64(1) {
		t.Fatal("serial filter", out, err)
	}
	q.Set("page", "2")
	out, err = a.Read(ctx, p, w, q)
	if err != nil || out["total"] != int64(1) || len(out["devices"].([]object)) != 0 {
		t.Fatal("page after last", out, err)
	}
	q.Set("source", "unknown")
	if _, err = a.Read(ctx, p, w, q); err == nil {
		t.Fatal("unknown source fell back to lab")
	}
	local, err := p.LocalPersonalMapping(w, "SAMPLE")
	if err != nil || local == nil || local.Device != personalCode || local.SupportsPCShell() {
		t.Fatal("local mapping trusted a capability without a live check", err)
	}
	live, err := p.Mapping(ctx, w, "SAMPLE")
	if err != nil || !live.SupportsPCShell() {
		t.Fatal("missing advertised PC capability", err)
	}
	if _, err = p.LocalPersonalMapping(w, "PAUSED"); err == nil {
		t.Fatal("accepted paused slot")
	}
	other := *p
	other.token = "another-example"
	q.Set("source", "personal")
	if _, err = a.Read(ctx, &other, w, q); err == nil {
		t.Fatal("accepted different profile")
	}
}

func personalScriptBody() object {
	d := authorScriptArgs()
	d["action"], d["request_id"] = "submit_script", strings.Repeat("b", 32)
	d["device_code"], d["board_sn"] = personalCode, "SAMPLE"
	d["target"], d["script"] = "pc", pcContent+"\n"
	return d
}

func TestAuthorPersonalSubmissionSchema(t *testing.T) {
	// The catalogue omits both presence and verification support. Only
	// submitCaseScript's deviceCode field identifies the allowed sources.
	for _, tc := range []struct {
		mode         string
		list, submit bool
	}{
		{"pc", true, true},
		{"board without PC component", true, true},
		{"room only", false, false},
		{"unrelated parameter", false, false},
		{"missing tool", false, false},
		{"invalid type", false, false},
		{"cursor loop", false, false},
		{"explicit denial", false, false},
		{"absent", false, false},
		{"local disconnect", true, false},
		{"service changed", true, false},
		{"worker stopped", true, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			d := personalScriptBody()
			if tc.mode == "board without PC component" {
				d["target"], d["script"] = "board", boardContent
			}
			row := object{"deviceCode": personalCode, "boardSn": "SAMPLE", "online": true, "state": "idle"}
			if tc.mode == "explicit denial" {
				row["scriptVerificationSupported"] = false
			}
			if tc.mode == "absent" {
				row["present"] = false
			}
			var lookups, writes atomic.Int32
			var submitting atomic.Bool
			p := personalFixtureCatalog(t, func(name string, args object) any {
				switch name {
				case "listPersonalDevices":
					return []object{row, {"deviceCode": "pc-example:12", "boardSn": "OTHER", "online": true, "state": "idle"}}
				case "readCaseShellGuide", "getCase":
					return authorScriptFixture(name)
				case "submitCaseScript":
					writes.Add(1)
					if args["deviceCode"] != personalCode || args["scriptContent"] != d["script"] || !submitting.Load() {
						t.Error("unexpected submit or changed board")
					}
					reply := authorScriptFixture(name)
					if d["target"] == "pc" {
						reply["contentSha"] = scriptFixture(pcContent)["contentSha"]
					}
					return reply
				}
				t.Error("unexpected lookup", name)
				return nil
			}, func(cursor string) object {
				if cursor == "" {
					lookups.Add(1)
					return object{"tools": []object{{"name": "listPersonalDevices", "inputSchema": object{"type": "object"}}}, "nextCursor": "second"}
				}
				if tc.mode == "cursor loop" {
					return object{"tools": []object{}, "nextCursor": cursor}
				}
				if tc.mode == "missing tool" {
					return object{"tools": []object{}}
				}
				prop := object{"type": "string", "description": "Use listRoomDevices or listPersonalDevices deviceCode"}
				if tc.mode == "invalid type" {
					prop["type"] = "array"
				}
				if tc.mode == "room only" || tc.mode == "service changed" && submitting.Load() {
					prop["description"] = "Use listRoomDevices code"
				}
				props := object{"deviceCode": prop}
				if tc.mode == "unrelated parameter" {
					delete(props, "deviceCode")
					props["scriptContent"] = prop
				}
				return object{"tools": []object{{"name": "submitCaseScript", "description": "listPersonalDevices", "inputSchema": object{"type": "object", "properties": props}}}}
			})
			p.LocalBoardPresent = func(serial string) bool {
				return serial == "SAMPLE" && !(tc.mode == "local disconnect" && submitting.Load())
			}
			p.LocalPCShell = func(_ context.Context, serial, code string) bool {
				return d["target"] == "pc" && code == personalCode && serial == "SAMPLE" && !(tc.mode == "worker stopped" && submitting.Load())
			}
			ctx, w, a := t.Context(), authorWorkbench(t, p), new(Authoring)
			page, err := a.Read(ctx, p, w, url.Values{"action": {"devices"}, "source": {"personal"}})
			if err != nil {
				t.Fatal(err)
			}
			rows := page["devices"].([]object)
			if len(rows) != 2 || rows[0]["available"] != tc.list || rows[1]["available"] != false || lookups.Load() != 1 {
				t.Fatal("unexpected preflight", rows, lookups.Load())
			}
			submitting.Store(true)
			_, err = a.Submit(ctx, p, w, d, nil)
			if (err == nil) != tc.submit || (writes.Load() == 1) != tc.submit || writes.Load() > 1 {
				t.Fatal("unexpected submit", err, writes.Load())
			}
			if (tc.mode == "explicit denial" && lookups.Load() != 1) || (tc.mode != "explicit denial" && lookups.Load() != 2) {
				t.Fatal("wrong number of capability checks", lookups.Load())
			}
		})
	}
}

func TestPersonalPCWorkerFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields object
		plan   bool
		verify bool
	}{
		{"old catalogue", nil, true, false},
		{"no verification", object{"present": true}, true, false},
		{"missing presence", object{"scriptVerificationSupported": true}, true, false},
		{"can verify", object{"present": true, "scriptVerificationSupported": true}, true, true},
		{"absent", object{"present": false, "scriptVerificationSupported": true}, false, false},
		{"invalid presence", object{"present": nil}, false, false},
		{"busy", object{"state": "busy"}, false, false},
		{"offline", object{"online": false}, false, false},
		{"no worker", object{"present": true, "scriptVerificationSupported": true}, false, false},
		{"other worker", object{"present": true, "capabilities": []string{"other"}}, false, false},
		{"empty capabilities", object{"present": true, "capabilities": []string{}}, false, false},
		{"null capabilities", object{"present": true, "capabilities": nil}, false, false},
		{"unknown owner", object{"boardSn": "DIFFERENT"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := authorPersonalRow()
			delete(row, "capabilities")
			delete(row, "present")
			delete(row, "scriptVerificationSupported")
			for name, value := range tc.fields {
				row[name] = value
			}
			var writes atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "listPersonalDevices":
					return []object{row}
				case "readCaseShellGuide", "getCase":
					return authorScriptFixture(name)
				case "submitCaseScript":
					writes.Add(1)
					reply := authorScriptFixture(name)
					reply["contentSha"] = scriptFixture(pcContent)["contentSha"]
					return reply
				}
				t.Error("unexpected lookup", name)
				return nil
			})
			ctx, w := t.Context(), authorWorkbench(t, p)
			active := tc.name != "no worker"
			p.LocalPCShell = func(_ context.Context, serial, device string) bool {
				if serial != "SAMPLE" || device != personalCode {
					t.Error("trusted an unconfirmed personal board")
				}
				return active
			}
			m, err := p.Mapping(ctx, w, "SAMPLE")
			if m.SupportsPCShell() != tc.plan || tc.plan && err != nil {
				t.Fatal("unexpected initial readiness", err)
			}
			if m != nil {
				if _, _, err = p.Match(ctx, m, "SAMPLE", "1-1", true); (err == nil) != tc.plan {
					t.Fatal("unexpected plan recheck", err)
				}
			}
			a := new(Authoring)
			result, err := a.Read(ctx, p, w, url.Values{"action": {"devices"}, "source": {"personal"}})
			if err != nil {
				t.Fatal(err)
			}
			rows := result["devices"].([]object)
			if (len(rows) == 1 && rows[0]["pc_shell"] == true && rows[0]["available"] == true) != tc.verify {
				t.Fatal("wrong verification availability", rows)
			}
			_, err = a.Submit(ctx, p, w, personalScriptBody(), nil)
			if (err == nil) != tc.verify || (writes.Load() == 1) != tc.verify {
				t.Fatal("wrong verification result", err, writes.Load())
			}
			if tc.plan {
				active = false
				if _, _, err = p.Match(ctx, m, "SAMPLE", "1-1", true); err == nil {
					t.Fatal("PC plan used an expired report")
				}
				if _, _, err = p.Match(ctx, m, "SAMPLE", "1-1", false); err != nil {
					t.Fatal("PC capability affected board plans", err)
				}
			}
		})
	}
}

func TestPersonalPCPlanKeepsCapabilitySource(t *testing.T) {
	var native atomic.Bool
	p := personalFixture(t, func(name string, args object) any {
		row := authorPersonalRow()
		if !native.Load() {
			delete(row, "capabilities")
		}
		return []object{row}
	})
	ctx, w := t.Context(), authorWorkbench(t, p)
	p.LocalPCShell = func(context.Context, string, string) bool { return true }
	for _, initial := range []bool{true, false} {
		native.Store(initial)
		m, err := p.Mapping(ctx, w, "SAMPLE")
		if err != nil || !m.SupportsPCShell() {
			t.Fatal("missing PC confirmation", err)
		}
		if _, _, err = p.Match(ctx, m, "SAMPLE", "1-1", true); err != nil {
			t.Fatal("unchanged capability source", err)
		}
		native.Store(!initial)
		if _, _, err = p.Match(ctx, m, "SAMPLE", "1-1", true); err == nil {
			t.Fatal("switched PC capability source after confirmation")
		}
	}
}

func TestAuthorPersonalReceipt(t *testing.T) {
	for _, mode := range []string{"pc", "board", "different digest", "lost", "rejected", "completed"} {
		t.Run(mode, func(t *testing.T) {
			d, row := personalScriptBody(), authorPersonalRow()
			want := "accepted"
			switch mode {
			case "board":
				d["target"], d["script"] = "board", boardContent
				delete(row, "capabilities")
			case "different digest", "lost":
				want = "unknown"
			case "rejected":
				want = "rejected"
			}
			digest := scriptFixture(pcContent)["contentSha"]
			var posts atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "listPersonalDevices":
					return []object{row}
				case "readCaseShellGuide", "getCase":
					return authorScriptFixture(name)
				case "submitCaseScript":
					posts.Add(1)
					if len(args) != 3 || args["deviceCode"] != personalCode || args["caseCode"] != "TC-1" || args["scriptContent"] != d["script"] {
						t.Error("lost selection or forwarded unrelated fields")
					}
					reply := authorScriptFixture(name)
					switch mode {
					case "lost":
						return "drop"
					case "rejected":
						return object{"accepted": false}
					case "pc":
						reply["contentSha"] = digest
					case "completed":
						reply["contentSha"], reply["status"] = digest, "failed"
					}
					return reply
				}
				t.Error("unexpected fallback", name)
				return nil
			})
			ctx, w, a := t.Context(), authorWorkbench(t, p), new(Authoring)
			approvals := 0
			after := func(receipt object) {
				approvals++
				if receipt["state"] != "accepted" || receipt["verify_id"] != verifyRef || receipt["content_sha"] != digest {
					t.Error("incomplete approval")
				}
				delete(receipt, "verify_id")
			}
			for range 2 {
				result, err := a.Submit(ctx, p, w, d, after)
				if (err == nil) != (want == "accepted") || result["state"] != want || want == "accepted" && result["verify_id"] != verifyRef {
					t.Fatal("wrong receipt", result, err)
				}
			}
			if posts.Load() != 1 || mode == "pc" && approvals != 1 || mode != "pc" && approvals != 0 {
				t.Fatal("unexpected repeat or host approval", posts.Load(), approvals)
			}
			raw, err := os.ReadFile(authorPath(w.Base, str(d["request_id"])))
			if err != nil || strings.Contains(string(raw), "printf") || strings.Contains(string(raw), "SAMPLE") {
				t.Fatal("receipt must omit script and serial", err)
			}
		})
	}
}

func TestAuthorPersonalPreflight(t *testing.T) {
	for _, mode := range []string{"missing serial", "wrong serial", "other node", "auto", "paused", "changed locally", "replaced",
		"absent", "legacy", "offline", "busy", "unsupported", "no capability"} {
		t.Run(mode, func(t *testing.T) {
			d, row := personalScriptBody(), authorPersonalRow()
			switch mode {
			case "missing serial":
				delete(d, "board_sn")
			case "wrong serial":
				d["board_sn"] = "OTHER"
			case "other node":
				d["device_code"], row["deviceCode"] = "pc-elsewhere:3", "pc-elsewhere:3"
			case "auto":
				d["device_code"] = "auto"
			case "paused":
				d["device_code"], row["deviceCode"] = "pc-example:4", "pc-example:4"
				d["board_sn"], row["boardSn"] = "PAUSED", "PAUSED"
			case "replaced":
				row["boardSn"] = "DIFFERENT"
			case "absent":
				delete(row, "present")
			case "legacy":
				delete(row, "scriptVerificationSupported")
			case "offline":
				row["online"] = false
			case "busy":
				row["state"] = "running"
			case "unsupported":
				row["scriptVerificationSupported"] = false
			case "no capability":
				row["capabilities"] = []string{"other"}
			}
			var w Workbench
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "listPersonalDevices":
					if mode == "changed locally" {
						if err := os.Remove(w.PersonalPath()); err != nil {
							t.Error(err)
						}
					}
					return []object{row}
				case "readCaseShellGuide", "getCase":
					return authorScriptFixture(name)
				}
				t.Error("unexpected write or lab lookup", name)
				return nil
			})
			w = authorWorkbench(t, p)
			a := new(Authoring)
			out, err := a.Submit(t.Context(), p, w, d, func(object) { t.Error("approved invalid submission") })
			if err == nil || out["state"] != "rejected" || mode == "legacy" && !strings.Contains(err.Error(), "升级") {
				t.Fatal("invalid device accepted or reason lost", out, err)
			}
		})
	}
}

func TestPersonalPublishedPCScript(t *testing.T) {
	for _, mode := range []string{"published", "pending", "board", "changed", "wrong digest", "legacy", "not found"} {
		t.Run(mode, func(t *testing.T) {
			doc := scriptFixture(pcContent)
			digest := str(doc["contentSha"])
			switch mode {
			case "board":
				doc = scriptFixture(boardContent)
				digest = str(doc["contentSha"])
			case "changed":
				doc = scriptFixture(pcContent + "# changed\n")
			case "wrong digest":
				doc["content"] = pcContent + "# changed\n"
			case "legacy":
				doc["engine"] = "titan"
			case "not found":
				doc["found"] = false
			}
			p := personalFixture(t, func(name string, args object) any {
				if args["caseCode"] != "TC-1" {
					t.Error("wrong case")
				}
				switch name {
				case "getCaseScript":
					return doc
				case "getCase":
					status := 2
					if mode == "pending" {
						status = 1
					}
					return object{"caseInfo": object{"caseId": 18, "caseCode": "TC-1", "caseName": "Demo", "executionMode": "script",
						"isAutomated": true, "isAutomationCompleted": true, "reviewStatus": status}}
				}
				t.Error("unexpected tool", name)
				return nil
			})
			content, err := p.PCScript(t.Context(), "TC-1", digest)
			if mode == "published" || mode == "pending" {
				if err != nil || content != pcContent {
					t.Fatal("published script unavailable", err)
				}
				item, err := p.personalDetail(t.Context(), 18, "TC-1")
				if err != nil || item["target"] != "pc" || item["script_sha256"] != digest || item["runnable"] != (mode == "published") {
					t.Fatal("unexpected PC case availability", item, err)
				}
			} else if err == nil || content != "" {
				t.Fatal("accepted unapproved script")
			}
		})
	}
}

func TestPersonalPCJobBinding(t *testing.T) {
	for _, mode := range []string{"waiting", "running", "invalid", "wrong plan", "completed", "multiple boards", "another board",
		"more jobs", "other job", "other slot", "finished job"} {
		t.Run(mode, func(t *testing.T) {
			var reads atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				reads.Add(1)
				if name != "getTaskOverview" || number(args["taskId"]) != 91 {
					t.Error("unexpected request", name)
				}
				row := exampleOverview(1)
				job := row["jobs"].([]object)[0]
				job["status"] = 1
				switch mode {
				case "waiting":
					job["status"] = 0
				case "wrong plan":
					row["taskId"] = 92
				case "completed":
					row["status"] = 2
				case "multiple boards":
					row["config"].(object)["deviceCodes"] = []string{personalCode, "pc-example:4"}
				case "another board":
					row["config"].(object)["deviceCodes"] = []string{"pc-example:4"}
				case "more jobs":
					row["jobTotal"] = 2
				case "other job":
					job["jobId"] = "91_2"
				case "other slot":
					job["deviceCode"] = "pc-example:4"
				case "finished job":
					job["status"] = 2
				}
				return row
			})
			m, err := p.LocalPersonalMapping(authorWorkbench(t, p), "SAMPLE")
			if err != nil {
				t.Fatal(err)
			}
			id, count := "91_1", int32(1)
			if mode == "invalid" {
				id, count = "", 0
			}
			err = p.MatchesPCJob(t.Context(), 91, id, m)
			if (err == nil) != (mode == "waiting" || mode == "running") || reads.Load() != count {
				t.Fatal("unexpected job selection or lookup count", err, reads.Load())
			}
		})
	}
}

func TestPersonalDeviceState(t *testing.T) {
	for _, tt := range []struct {
		row  object
		want string
	}{
		{object{"online": true, "state": "idle"}, "idle"},
		{object{"online": true, "present": false, "state": "idle"}, "unbound"},
		{object{"online": false, "present": true, "state": "idle"}, "offline"},
		{object{"online": true, "present": true, "state": "reserved"}, "reserved"},
		{object{"online": true, "present": true, "state": "unexpected"}, "unknown"},
	} {
		if got := personalDeviceState(tt.row); got != tt.want {
			t.Errorf("got %s, want %s", got, tt.want)
		}
	}
}
