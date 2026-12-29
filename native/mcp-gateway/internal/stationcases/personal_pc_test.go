package stationcases

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestPublishedPCScriptFromPlatform(t *testing.T) {
	const script = "#!/bin/sh\n# @case.target pc\necho ok\n"
	d := PCDispatch{Job: "91_1", Ref: strconv.FormatInt(remoteCase, 10), Code: "TC-1", Round: 1, Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(script)))}
	for _, mode := range []string{"web", "scoped", "wrong plan project", "missing project", "effective", "ineffective", "different project", "other version", "delayed", "round-500", "round-1000", "round-1001", "too-many", "unbound", "offline", "unsupported", "different owner", "ended", "unreviewed", "unfinished", "visual", "modified", "board script", "other job board", "wrong case", "wrong ref", "finished job", "next round", "cancelled", "duplicate job"} {
		t.Run(mode, func(t *testing.T) {
			d := d
			switch mode {
			case "round-500":
				d.Round = 500
			case "round-1000":
				d.Round = 1000
			case "round-1001":
				d.Round = 1001
			}
			var reads atomic.Int32
			var schema func(string) object
			if mode == "scoped" || mode == "wrong plan project" || mode == "missing project" {
				schema = currentProjectTools
			}
			p := personalFixtureCatalog(t, func(name string, args object) any {
				switch name {
				case "listPersonalDevices":
					b := object{"deviceCode": personalCode, "boardSn": "SAMPLE", "online": mode != "offline", "state": "busy"}
					if mode == "unbound" {
						b["boardSn"] = "another"
					}
					if mode == "unsupported" {
						b["capabilities"] = []string{}
					}
					return []object{b}
				case "listTestPlans":
					if schema != nil && args["project"] != "P" || schema == nil && args["project"] != nil {
						t.Error("plan scope", args)
					}
					if args["mineOnly"] != true || number(args["status"]) != 1 {
						t.Error("unscoped plan lookup")
					}
					id := 91
					if mode == "different owner" {
						id = 99
					}
					return object{"list": []object{{"taskId": id, "name": "User plan", "status": 1}}, "pageNo": 1, "total": 1}
				case "getCase":
					if args["caseCode"] != d.Code {
						t.Error("case mismatch")
					}
					c := object{"caseCode": d.Code, "caseId": 1, "executionMode": "script", "reviewStatus": 2, "isAutomated": true, "isAutomationCompleted": mode != "unfinished"}
					if mode == "unreviewed" {
						c["reviewStatus"] = 1
					}
					if mode == "visual" {
						c["executionMode"] = "ai_visual"
					}
					switch mode {
					case "effective", "other version", "scoped", "wrong plan project":
						c["reviewStatus"] = 0
						fallthrough
					case "ineffective", "different project":
						return object{"caseInfo": c, "caseLabels": object{"project": "Example"}}
					}
					return object{"caseInfo": c}
				case "listProjects":
					if mode == "different project" {
						return []object{{"code": "Other", "name": "Other"}}
					}
					return []object{{"code": "P", "name": "Example"}}
				case "listCases":
					if args["project"] != "P" || args["caseCode"] != d.Code {
						t.Error("missing catalogue scope", args)
					}
					return object{"list": []object{{"caseId": 1, "caseCode": d.Code, "effective": mode != "ineffective"}}, "total": 1, "pageNo": 1}
				case "getCaseScript":
					s := script
					if mode == "modified" || mode == "other version" {
						s += "echo changed\n"
					}
					if mode == "board script" {
						s = "echo board\n"
					}
					return object{"caseCode": d.Code, "engine": "shell", "found": true, "content": s, "contentSha": fmt.Sprintf("%x", sha256.Sum256([]byte(s)))}
				case "getTaskOverview":
					if number(args["taskId"]) != 91 {
						t.Error("wrong plan")
					}
					n := reads.Add(1)
					row := exampleOverview(1)
					row["taskName"] = "User plan"
					if mode == "scoped" {
						row["config"] = object{"projectCode": "P"}
					}
					if mode == "wrong plan project" {
						row["config"] = object{"projectCode": "Other"}
					}
					j := row["jobs"].([]object)[0]
					j["status"] = 1
					c := j["cases"].([]object)[0]
					c["status"], c["totalRounds"] = 2, 1
					switch mode {
					case "round-500", "round-1000":
						c["totalRounds"], c["times"] = d.Round, d.Round
					case "too-many":
						c["times"] = 1001
					case "ended":
						row["status"] = 2
					case "delayed":
						if n == 1 {
							c["status"], c["totalRounds"] = 5, 0
						}
					case "other job board":
						j["deviceCode"] = "pc-example:9"
					case "wrong case":
						c["caseCode"] = "TC-2"
					case "wrong ref":
						c["caseOnlyId"] = 17
					case "finished job":
						j["status"] = 2
					case "next round":
						c["totalRounds"] = 2
					case "cancelled":
						c["status"] = -6
					case "duplicate job":
						row["jobs"] = []object{j, j}
						row["jobTotal"] = 2
					}
					return row
				default:
					t.Error("unexpected MCP write or tool", name)
					return nil
				}
			}, schema)
			m, err := p.LocalPersonalMapping(authorWorkbench(t, p), "SAMPLE")
			if err != nil {
				t.Fatal(err)
			}
			s, err := p.PublishedPCScript(t.Context(), m, d)
			if mode == "web" || mode == "scoped" || mode == "effective" || mode == "delayed" || mode == "round-500" || mode == "round-1000" {
				if err != nil || s != script || mode == "delayed" && reads.Load() != 2 {
					t.Fatal("valid web plan", err, reads.Load())
				}
			} else if err == nil || s != "" {
				t.Fatal("unexpected script release")
			}
		})
	}
}
