package stationcases

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	guideRevision = "1234567890abcdef1234567890abcdef12345678"
	verifyRef     = "7085def2-e0cd-42e5-84c7-b19721a7d62a"
	boardContent  = "#!/bin/sh\nprintf '##CASE_RESULT## sample'  \n"
	pcContent     = "#!/bin/sh\n# @case.target pc\nprintf '##CASE_RESULT## sample'\n"
)

func authorScriptArgs() object {
	return object{"case_code": "TC-1", "target": "board", "guide_commit": guideRevision, "script": boardContent, "device_code": "room-2"}
}

func authorScriptFixture(name string) object {
	switch name {
	case "readCaseShellGuide":
		return object{"available": true, "guide": "example", "commit": guideRevision}
	case "getCase":
		return object{"caseInfo": object{"caseCode": "TC-1", "executionMode": "script"}}
	case "listRoomDevices":
		return object{"pageNo": 1, "total": 2, "list": []object{
			{"code": "room-22", "state": "idle", "claimedBy": "hidden"},
			{"code": "room-2", "state": "idle", "claimedBy": "hidden", "claimedByMe": true},
		}}
	case "submitCaseScript":
		return object{"accepted": true, "caseCode": "TC-1", "verifyId": verifyRef, "status": "queued", "engine": "shell",
			"contentSha": fmt.Sprintf("%x", sha256.Sum256([]byte(boardContent)))}
	default:
		return nil
	}
}

func TestAuthorScriptCatalogue(t *testing.T) {
	ctx := t.Context()
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "getCaseScript":
			switch args["caseCode"] {
			case "TC-1":
				doc := scriptFixture(pcContent)
				doc["private"] = "hidden"
				return doc
			case "TC-2":
				return object{"caseCode": "TC-2", "found": false, "message": "not found"}
			case "TC-3":
				doc := scriptFixture(boardContent)
				doc["caseCode"], doc["engine"] = "TC-3", "titan"
				return doc
			case "TC-4":
				doc := scriptFixture(pcContent)
				doc["caseCode"], doc["content"] = "TC-4", boardContent
				return doc
			}
		case "listRoomDevices":
			if args["deviceCode"] != "room" || number(args["pageNo"]) != 2 || number(args["pageSize"]) != 20 {
				t.Error("device filter lost")
			}
			row := authorScriptFixture(name)
			row["pageNo"], row["total"] = 2, 22
			return row
		case "readCaseShellGuide":
			return authorScriptFixture(name)
		}
		t.Error("unexpected write or lookup", name)
		return nil
	})
	guide, err := p.authorScript(ctx, Workbench{}, "guide", nil)
	if err != nil || guide["commit"] != guideRevision || guide["guide"] != "example" {
		t.Fatal("guide", err)
	}
	devices, err := p.authorScript(ctx, Workbench{}, "devices", object{"query": "room", "page": json.Number("2")})
	list, _ := devices["devices"].([]object)
	if err != nil || devices["source"] != "room" || len(list) != 2 || list[0]["available"] != false || list[1]["available"] != true ||
		list[1]["claimed_by_me"] != true || strings.Contains(fmt.Sprint(devices), "hidden") {
		t.Fatal("room list", err)
	}
	for code, want := range map[string]string{"TC-1": "pc", "TC-2": "", "TC-3": "unverified"} {
		row, err := p.authorScript(ctx, Workbench{}, "script", object{"case_code": code})
		if err != nil || row["found"] != (want != "") || str(row["target"]) != want || row["case_code"] != code || row["private"] != nil {
			t.Fatal("script", code, err)
		}
	}
	if _, err := p.authorScript(ctx, Workbench{}, "script", object{"case_code": "TC-4"}); err == nil {
		t.Fatal("script digest mismatch")
	}
}

func TestAuthorScriptSubmit(t *testing.T) {
	for _, mode := range []string{"explicit", "auto", "lost", "rejected", "mismatched", "changed-id", "hash-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			d := authorScriptArgs()
			if mode == "auto" {
				d["device_code"], d["target"], d["script"] = "auto", "pc", strings.TrimSuffix(pcContent, "\n")
			}
			var posts, checked atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				row := authorScriptFixture(name)
				switch name {
				case "readCaseShellGuide", "getCase":
					return row
				case "listRoomDevices":
					checked.Add(1)
					if args["deviceCode"] != "room-2" {
						t.Error("device lookup lost binding")
					}
					return row
				case "submitCaseScript":
					posts.Add(1)
					if args["caseCode"] != "TC-1" || args["scriptContent"] != d["script"] || args["target"] != nil ||
						mode == "auto" && len(args) != 2 || mode != "auto" && (len(args) != 3 || args["deviceCode"] != "room-2") {
						t.Error("wrong submission")
					}
					switch mode {
					case "auto":
						row["contentSha"] = fmt.Sprintf("%x", sha256.Sum256([]byte(pcContent)))
					case "lost":
						return "drop"
					case "rejected":
						return object{"accepted": false, "message": boardContent}
					case "mismatched":
						row["caseCode"] = "TC-2"
					case "changed-id":
						row["verifyId"] = "invalid"
					case "hash-mismatch":
						row["contentSha"] = guideRevision
					}
					return row
				default:
					t.Error("unexpected tool", name)
					return nil
				}
			})
			out, err := p.authorScript(t.Context(), Workbench{}, "submit_script", d)
			if posts.Load() != 1 || (mode != "auto") != (checked.Load() == 1) {
				t.Fatal("wrong number of writes or verification target selection")
			}
			if mode == "explicit" || mode == "auto" {
				if err != nil || out["accepted"] != true || out["case_code"] != "TC-1" || out["verify_id"] != verifyRef ||
					out["status"] != "queued" || out["merge_status"] != nil || strings.Contains(fmt.Sprint(out), "printf") {
					t.Fatal("submission", err)
				}
				return
			}
			var failure *Error
			if !errors.As(err, &failure) || (failure.Status == 409) != (mode == "rejected") || strings.Contains(err.Error(), "printf") {
				t.Fatal("unexpected response")
			}
		})
	}
}

func TestAuthorScriptPreflight(t *testing.T) {
	for _, mode := range []string{"busy", "claimed", "personal", "stale", "visual", "wrong-case", "malformed", "local"} {
		t.Run(mode, func(t *testing.T) {
			p := personalFixture(t, func(name string, args object) any {
				if mode == "local" {
					t.Error("invalid local input reached platform")
				}
				row := authorScriptFixture(name)
				switch name {
				case "readCaseShellGuide":
					if mode == "stale" {
						row["commit"] = strings.Repeat("a", 40)
					}
				case "getCase":
					if mode == "visual" {
						row["caseInfo"].(object)["executionMode"] = "ai_visual"
					} else if mode == "wrong-case" {
						row["caseInfo"].(object)["caseCode"] = "TC-2"
					}
				case "listRoomDevices":
					dev := row["list"].([]object)[1]
					switch mode {
					case "busy":
						dev["state"] = "testing"
					case "claimed":
						dev["claimedByMe"] = false
					case "malformed":
						row["pageNo"] = 2
					}
				default:
					t.Error("unexpected submission", name)
				}
				return row
			})
			inputs := []object{{}}
			switch mode {
			case "personal":
				inputs = []object{{"device_code": personalCode}}
			case "local":
				inputs = []object{{"device_code": ""}, {"device_code": " auto "}, {"guide_commit": ""}, {"target": "pc"},
					{"script": pcContent}, {"script": "not a script"}, {"script": "#!/bin/sh\necho sample"},
					{"script": boardContent + strings.Repeat("字", 21*1024)}, {"case_code": strings.Repeat("X", 101)},
					{"target": "pc", "script": strings.Replace(pcContent, "target pc", "target\u00a0pc", 1)}}
			}
			for _, changes := range inputs {
				args := authorScriptArgs()
				maps.Copy(args, changes)
				var failure *Error
				if _, err := p.authorScript(t.Context(), Workbench{}, "submit_script", args); !errors.As(err, &failure) || failure.Status >= 500 {
					t.Fatal("did not report a definite rejection", err)
				}
			}
		})
	}
}

func TestAuthorScriptVerification(t *testing.T) {
	for _, mode := range []string{"queued", "passed", "merged", "conflict", "failed", "absent", "changed-id", "wrong-case", "invalid-id", "invalid-state"} {
		t.Run(mode, func(t *testing.T) {
			args := object{"case_code": "TC-1", "verify_id": verifyRef}
			switch mode {
			case "absent":
				delete(args, "verify_id")
			case "invalid-id":
				args["verify_id"] = ""
			}
			p := personalFixture(t, func(name string, d object) any {
				if name != "getCaseScriptVerifyResult" || d["caseCode"] != "TC-1" || d["verifyId"] != args["verify_id"] || mode == "invalid-id" {
					t.Error("verification lookup lost original request")
				}
				row := object{"caseCode": "TC-1", "verifyId": verifyRef, "terminal": true, "status": "passed", "mergeStatus": "pending", "titanOutput": "result"}
				switch mode {
				case "queued":
					row["status"], row["terminal"] = "queued", false
				case "failed":
					row["status"], row["mergeStatus"], row["errorMsg"] = "failed", "skipped", "check failed"
				case "merged":
					row["mergeStatus"], row["mergeCommit"] = "merged", guideRevision
				case "conflict":
					row["mergeStatus"], row["mergeError"] = "conflict", "resolve"
				case "absent":
					return object{"caseCode": "TC-1", "status": "error", "terminal": true, "errorMsg": "No record"}
				case "changed-id":
					row["verifyId"] = strings.Replace(verifyRef, "70", "71", 1)
				case "wrong-case":
					row["caseCode"] = "TC-2"
				case "invalid-state":
					row["terminal"] = false
				}
				return row
			})
			row, err := p.authorScript(t.Context(), Workbench{}, "verification", args)
			switch mode {
			case "invalid-id", "changed-id", "wrong-case", "invalid-state":
				if err == nil {
					t.Fatal("invalid verification accepted")
				}
				return
			case "absent":
				if err != nil || row["verify_id"] != nil || row["verification_error"] != "No record" {
					t.Fatal("missing verification", err)
				}
				return
			}
			if err != nil || row["verify_id"] != verifyRef || row["output"] != "result" || row["terminal"] != (mode != "queued") ||
				(row["merge_status"] == "merged") != (mode == "merged") || (row["merge_commit"] == guideRevision) != (mode == "merged") ||
				(row["merge_error"] == "resolve") != (mode == "conflict") || (row["verification_error"] == "check failed") != (mode == "failed") {
				t.Fatal("verification and merge status were conflated", err)
			}
		})
	}
}
