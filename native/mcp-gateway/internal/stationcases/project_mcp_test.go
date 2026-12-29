package stationcases

import (
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
)

// The current MCP accepts one project code on creation, never on updates.
func currentProjectTools(string) object {
	var tools []object
	for _, name := range []string{"createCase", "listTestPlans", "listCases", "updateCase"} {
		props := object{}
		if name != "updateCase" {
			props["project"] = object{"type": "string"}
		}
		if name == "updateCase" || name == "createCase" {
			props["caseType"] = object{"type": "string"}
		}
		tools = append(tools, object{"name": name, "inputSchema": object{"type": "object", "properties": props}})
	}
	return object{"tools": tools}
}

func TestSingleProjectDefinition(t *testing.T) {
	var creates, updates atomic.Int32
	p := personalFixtureCatalog(t, func(name string, args object) any {
		switch name {
		case "listCaseLabelDictionary":
			return definitionDictionary()
		case "listProjects":
			return []object{{"code": "D", "name": "演示项目"}, {"code": "Other", "name": "另一项目"}}
		case "createCase":
			creates.Add(1)
			if args["project"] != "D" || args["projects"] != nil || args["caseType"] != "功能测试" || args["codePrefix"] != "DEMO_CASE" {
				t.Error("create", args)
			}
			return object{"success": true, "caseCode": "D_" + definitionCode, "caseId": 42, "effective": false}
		case "getCase":
			raw := editableDefinition()
			labels := raw["caseLabels"].(object)
			delete(labels, "projects")
			labels["project"] = "演示项目"
			raw["caseInfo"].(object)["remark"] = "preserve"
			return raw
		case "updateCase":
			updates.Add(1)
			if args["project"] != nil || args["projects"] != nil || args["caseType"] != "功能测试" || args["remark"] != nil || args["caseName"] != "检查系统设置" {
				t.Error("replacement", args)
			}
			return object{"success": true, "caseCode": definitionCode, "caseId": 42, "effective": false}
		}
		t.Error("unexpected tool", name)
		return nil
	}, currentProjectTools)
	ctx := t.Context()
	opts, err := p.authorDefinition(ctx, "options", nil)
	if err != nil || opts["single_project"] != true {
		t.Fatal(opts, err)
	}
	for _, bad := range []string{"empty", "multiple", "type"} {
		d := definitionForm()
		switch bad {
		case "empty":
			delete(d, "projects")
		case "multiple":
			d["projects"] = []any{"D", "Other"}
		case "type":
			delete(d, "case_type")
		}
		if _, err := p.authorDefinition(ctx, "create", d); err == nil {
			t.Error("accepted", bad)
		}
	}
	out, err := p.authorDefinition(ctx, "create", definitionForm())
	if err != nil || out["case_code"] != "D_"+definitionCode || out["effective"] != false || creates.Load() != 1 {
		t.Fatal(out, err, creates.Load())
	}
	patch := definitionPatch(t, p, object{"name": "检查系统设置"})
	out, err = p.authorDefinition(ctx, "update", patch)
	if err != nil || out["effective"] != false || updates.Load() != 1 {
		t.Fatal(out, err, updates.Load())
	}
	if !allocatedCode("DEBIAN_DEMO_CASE_0001", "DEMO_CASE", "Debian") || allocatedCode("K3_DEMO_CASE_0001", "DEMO_CASE", "Debian") || allocatedCode("DEMO_CASE_0001", "DEMO_CASE", "Debian") {
		t.Fatal("wrong project receipt")
	}
}

func TestSingleProjectHistory(t *testing.T) {
	var reads atomic.Int32
	p := personalFixtureCatalog(t, func(name string, args object) any {
		switch name {
		case "listPersonalDevices":
			return []object{authorPersonalRow()}
		case "listProjects":
			return []object{{"code": "K3", "name": "K3"}, {"code": "Debian", "name": "Debian"}, {"code": "K1", "name": "K1"}, {"code": "off", "name": "off", "enabled": false}}
		case "listTestPlans":
			reads.Add(1)
			project := str(args["project"])
			if !slices.Contains([]string{"Debian", "K1", "K3"}, project) || number(args["pageNo"]) != 1 || number(args["pageSize"]) != 3 || number(args["status"]) != 1 {
				t.Error("plan scope", args)
			}
			id := map[string]int{"Debian": 91, "K1": 92, "K3": 93}[project]
			return object{"list": []object{{"taskId": id, "createTime": map[int]string{91: "a", 92: "b", 93: "c"}[id]}}, "pageNo": 1, "total": 4}
		case "getTaskOverview":
			id := number(args["taskId"])
			row := exampleOverview(1)
			row["taskId"] = id
			row["config"] = object{"projectCode": map[int64]string{91: "Debian", 92: "K1", 93: "OTHER"}[id], "deviceCodes": []string{personalCode}}
			row["jobTotal"] = 0
			row["jobs"] = []object{}
			return row
		}
		t.Error("unexpected tool", name)
		return nil
	}, currentProjectTools)
	paths := authorWorkbench(t, p)
	result, err := p.Plans(t.Context(), paths, "SAMPLE", url.Values{"status": {"running"}})
	if err != nil || result["partial"] != true || result["has_more"] != true || reads.Load() != 3 {
		t.Fatal(result, err, reads.Load())
	}
	rows := result["plans"].([]object)
	if len(rows) != 2 || rows[0]["plan_id"] != "92" || rows[1]["plan_id"] != "91" {
		t.Fatal(rows)
	}
	if _, err := p.Plans(t.Context(), paths, "SAMPLE", url.Values{"plan_id": {"91"}}); err != nil || reads.Load() != 3 {
		t.Fatal("exact plan", err)
	}
}
