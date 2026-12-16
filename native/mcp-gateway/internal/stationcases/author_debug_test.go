package stationcases

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestCaseDebugCreateSubmitVerifyAndUpdate(t *testing.T) {
	var creates, submits, changes, reads atomic.Int32
	p := personalFixture(t, func(tool string, args object) any {
		switch tool {
		case "listCaseLabelDictionary":
			return definitionDictionary()
		case "createCase":
			creates.Add(1)
			return object{"success": true, "caseId": 42, "caseCode": definitionCode, "effective": true}
		case "getCase":
			return editableDefinition()
		case "updateCase":
			changes.Add(1)
			if args["caseName"] != "新版" || args["caseCode"] != definitionCode || args["creation_request_id"] != nil {
				t.Error("wrong replacement")
			}
			return object{"success": true, "caseId": 42, "caseCode": definitionCode, "effective": true}
		case "listPersonalDevices":
			return []object{authorPersonalRow(), {"deviceCode": "pc-example:12", "boardSn": "OTHER", "nodeName": "SAMPLE"}}
		case "readCaseShellGuide":
			return authorScriptFixture(tool)
		case "submitCaseScript":
			submits.Add(1)
			if args["deviceCode"] != personalCode || args["scriptContent"] != boardContent || args["caseCode"] != definitionCode || len(args) != 3 {
				t.Error("wrong script or slot")
			}
			ack := authorScriptFixture(tool)
			ack["caseCode"] = definitionCode
			return ack
		case "getCaseScript":
			if len(args) != 1 || args["caseCode"] != definitionCode {
				t.Error("wrong script comparison", args)
			}
			row := scriptFixture(boardContent)
			switch reads.Add(1) {
			case 1:
				row = scriptFixture("#!/bin/sh\necho old\n")
			case 2:
				row = object{"found": false}
			case 3:
				row["contentSha"] = "unexpected"
			}
			row["caseCode"] = definitionCode
			return row
		case "getCaseScriptVerifyResult":
			if args["verifyId"] != verifyRef || args["caseCode"] != definitionCode || len(args) != 2 {
				t.Error("wrong verification")
			}
			return object{"verifyId": verifyRef, "caseCode": definitionCode, "status": "passed", "terminal": true, "mergeStatus": "merged"}
		default:
			t.Error("unexpected tool", tool)
			return nil
		}
	})
	var a Authoring
	w := authorWorkbench(t, p)
	d := stationaccess.CaseDebug{Serial: "SAMPLE"}
	call := func(actor string, q url.Values, data object, ok bool) object {
		t.Helper()
		out, err := a.ByDebugger(t.Context(), p, w, actor, d, q, data, nil)
		if (err == nil) != ok {
			t.Fatalf("%s %s %s: %v %#v", actor, q.Get("action"), data["action"], err, out)
		}
		return out
	}
	read := func(action string) url.Values { return url.Values{"view": {"authoring"}, "action": {action}} }
	devices := call("one", read("devices"), nil, true)
	if devices["total"] != 1 || devices["devices"].([]object)[0]["board_sn"] != "SAMPLE" {
		t.Fatal("not isolated", devices)
	}
	for _, action := range []string{"self_review", "submit_review", "delete"} {
		call("one", nil, object{"action": action}, false)
	}
	call("one", read("reviewers"), nil, false)
	create := authorCreateBody()
	first := call("one", nil, create, true)
	if first["effective"] != true || first["case_code"] != definitionCode {
		t.Fatal(first)
	}
	call("one", nil, create, true)
	script := authorScriptArgs()
	script["action"], script["request_id"], script["device_code"], script["board_sn"], script["case_code"] = "submit_script", strings.Repeat("c", 32), personalCode, d.Serial, definitionCode
	call("one", nil, script, false)
	script["creation_request_id"] = first["request_id"]
	call("two", nil, script, false)
	for k, v := range (object{"case_code": "OTHER", "board_sn": "OTHER", "target": "pc", "creation_request_id": "bad"}) {
		bad := maps.Clone(script)
		bad[k] = v
		call("one", nil, bad, false)
	}
	sent := call("one", nil, script, true)
	if sent["verify_id"] != verifyRef {
		t.Fatal(sent)
	}
	call("one", nil, script, true)
	v := read("verification")
	v.Set("case_code", definitionCode)
	v.Set("verify_id", verifyRef)
	call("one", v, nil, false)
	v.Set("request_id", str(sent["request_id"]))
	call("two", v, nil, false)
	for _, want := range []string{"different", "missing", "unknown", "ready"} {
		reply := call("one", v, nil, true)
		if reply["status"] != "passed" || reply["merge_status"] != "merged" || reply["script_sync"] != want ||
			reply["submitted_sha256"] != sent["content_sha"] || reply["content"] != nil ||
			(reply["published_sha256"] == sent["content_sha"]) != (want == "ready") {
			t.Fatal(reply)
		}
	}
	if row, err := a.Read(t.Context(), p, w, v); err != nil || row["script_sync"] != "ready" {
		t.Fatal(row, err)
	}
	if reads.Load() != 5 || submits.Load() != 1 {
		t.Fatal("verification lookup resubmitted a script or used the wrong index")
	}
	v.Set("verify_id", strings.Repeat("0", 8)+verifyRef[8:])
	call("one", v, nil, false)
	q := read("case")
	q.Set("case_code", definitionCode)
	current := call("one", q, nil, true)
	if current["revision"] == nil || current["has_draft"] != false || current["case"].(object)["owner"] != nil || current["self_review"] != nil {
		t.Fatal(current)
	}
	edit := object{"action": "update", "case_code": definitionCode, "request_id": strings.Repeat("d", 32), "revision": current["revision"], "name": "新版", "creation_request_id": sent["request_id"]}
	call("one", nil, edit, false)
	edit["creation_request_id"] = first["request_id"]
	call("two", nil, edit, false)
	if result := call("one", nil, edit, true); result["effective"] != true {
		t.Fatal(result)
	}
	call("one", nil, edit, true)
	if creates.Load() != 1 || submits.Load() != 1 || changes.Load() != 1 {
		t.Fatal("unexpected upstream write count")
	}
}

func TestCaseDebuggerPinsPCFile(t *testing.T) {
	var posts, approved atomic.Int32
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(pcContent)))
	p := personalFixture(t, func(tool string, args object) any {
		switch tool {
		case "listPersonalDevices":
			return []object{authorPersonalRow()}
		case "submitCaseScript":
			posts.Add(1)
			ack := authorScriptFixture(tool)
			ack["contentSha"] = digest
			return ack
		}
		return authorScriptFixture(tool)
	})
	var a Authoring
	w := authorWorkbench(t, p)
	d := stationaccess.CaseDebug{Serial: "SAMPLE", CaseCode: "TC-1", PCScriptSHA256: digest}
	call := func(binding stationaccess.CaseDebug, data object, ok bool) {
		t.Helper()
		out, err := a.ByDebugger(t.Context(), p, w, "one", binding, nil, data, func(ack object) { approved.Add(1) })
		if (err == nil) != ok {
			t.Fatal(err, out)
		}
	}
	script := personalScriptBody()
	for _, bad := range []stationaccess.CaseDebug{{Serial: "SAMPLE", CaseCode: "TC-1"}, {Serial: "OTHER", CaseCode: d.CaseCode, PCScriptSHA256: digest}, {Serial: "SAMPLE", CaseCode: "DIFFERENT", PCScriptSHA256: digest}} {
		call(bad, script, false)
	}
	modified := maps.Clone(script)
	modified["script"] = pcContent + "# changed\n"
	call(d, modified, false)
	call(d, script, true)
	call(d, script, true)
	if posts.Load() != 1 || approved.Load() != 1 {
		t.Fatal("wrong number of PC submissions or approvals", posts.Load(), approved.Load())
	}
}
