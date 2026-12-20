package stationcases

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAssignedPlanHistory(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "listPersonalDevices":
			return []object{authorPersonalRow(), {"deviceCode": "pc-example:12", "boardSn": "OTHER", "online": false},
				{"deviceCode": "pc-example:4", "boardSn": "PAUSED"}, {"deviceCode": "pc-example:5", "boardSn": "NEW"}}
		case "listTestPlans":
			if number(args["pageNo"]) != 2 || number(args["status"]) != 1 || args["mineOnly"] != nil {
				t.Error("wrong list arguments", args)
			}
			return object{"pageNo": 2, "total": 27, "list": []object{{"taskId": 91}, {"taskId": 92}, {"taskId": 93}, {"taskId": 94}}}
		case "getTaskOverview":
			id := number(args["taskId"])
			item := exampleOverview(1)
			item["taskId"] = id
			item["cases"] = []object{{"caseName": "not assigned"}}
			item["config"] = object{"deviceCodes": []string{}, "boardUser": "private", "imageUrl": "private"}
			item["jobs"] = []object{{"jobId": "sample", "deviceCode": "pc-example:4", "cases": []object{{"caseName": "private"}}}}
			switch id {
			case 91:
				item["jobTotal"] = 3
				item["jobs"] = []object{{"jobId": "91_1", "deviceCode": personalCode, "cases": []object{{
					"caseOnlyId": remoteCase, "caseCode": "SELECTED", "caseName": "Board example", "statusName": "running", "times": 500,
					"totalRounds": 72, "failedRounds": []int{22}, "result": "private"}}},
					{"jobId": "91_2", "deviceCode": "pc-example:12", "cases": []object{{"caseOnlyId": 4, "caseCode": "OTHER-BOARD"}}},
					{"jobId": "91_3", "deviceCode": "pc-example:5", "cases": []object{{"caseName": "private"}}}}
			case 92:
				item["jobTotal"] = 0
				item["jobs"] = []object{}
				item["config"] = object{"deviceCodes": []string{personalCode}}
			case 94:
				return "hidden"
			}
			return item
		default:
			t.Error("unexpected operation", name)
			return nil
		}
	})
	paths := authorWorkbench(t, p)
	for _, serial := range []string{"", "SAMPLE", "OTHER"} {
		data, err := p.Plans(t.Context(), paths, serial, nil, url.Values{"status": {"running"}, "page": {"2"}})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(data)
		got := string(raw)
		if strings.Contains(got, "private") || strings.Contains(got, "not assigned") || data["has_more"] != true || data["partial"] != true || strings.Contains(got, "passed") {
			t.Fatal(got)
		}
		if strings.Contains(got, "OTHER-BOARD") != (serial != "SAMPLE") || strings.Contains(got, "SELECTED") != (serial != "OTHER") ||
			strings.Contains(got, "9007199254740993") != (serial != "OTHER") || strings.Contains(got, "taskdetail?id=92") != (serial != "OTHER") || strings.Contains(got, "taskdetail?id=93") {
			t.Fatal(serial, got)
		}
	}
	for _, serial := range []string{"PAUSED", "REPLACED", "UNKNOWN"} {
		data, err := p.Plans(t.Context(), paths, serial, nil, url.Values{"plan_id": {"91"}})
		if err != nil || data["mapped"] != false || len(data["plans"].([]object)) != 0 {
			t.Fatal(serial, data, err)
		}
	}
	for _, query := range []url.Values{{"plan_id": {"bad"}}, {"page": {"0"}}, {"plan_id": {"91"}, "status": {"running"}}} {
		if _, err := p.Plans(t.Context(), paths, "SAMPLE", nil, query); err == nil {
			t.Fatal(query)
		}
	}
}

func TestPlanLogBindsJobAcrossPages(t *testing.T) {
	repeat := false
	p := personalFixture(t, func(name string, args object) any {
		if name == "getTestJobLog" {
			if args["jobId"] != "91_101" {
				t.Error("unrelated job")
			}
			return object{"lines": []any{}}
		}
		if name != "getTaskOverview" {
			t.Error(name)
		}
		row := exampleOverview(1)
		row["jobTotal"] = 101
		if number(args["pageNo"]) == 2 && !repeat {
			row["jobs"].([]object)[0]["jobId"] = "91_101"
		} else {
			jobs := []object{}
			for i := 1; i <= 100; i++ {
				jobs = append(jobs, object{"jobId": fmt.Sprintf("91_%d", i), "deviceCode": personalCode})
			}
			row["jobs"] = jobs
		}
		return row
	})
	query := url.Values{"plan_id": {"91"}, "job_id": {"91_101"}}
	m := &Mapping{Code: personalCode, serial: "SAMPLE"}
	if data, e := p.PersonalHistory(t.Context(), m, query); e != nil || data["job_id"] != "91_101" {
		t.Fatal(e, data)
	}
	if _, e := p.PersonalHistory(t.Context(), &Mapping{Code: "pc-example:8", serial: "OTHER"}, query); e == nil {
		t.Fatal("foreign job")
	}
	repeat = true
	if _, e := p.PersonalHistory(t.Context(), m, query); e == nil {
		t.Fatal("repeated job page")
	}
}

func TestLabPlanHistory(t *testing.T) {
	p := fixturePlatform(t, func(r *http.Request, body object) any {
		switch strings.TrimPrefix(r.URL.Path, "/api") {
		case "/deviceBoard/listVO":
			return object{"total": 1, "list": []object{{"code": "ABC", "deviceId": "lab:1", "decklabSerial": "BOARD", "decklabSlot": 1}}}
		case "/taskInfo/page":
			return object{"total": 1, "list": []object{{"id": 7, "name": "demo", "status": 2, "isPass": false}}}
		case "/taskInfo/taskDevice/list/7":
			return []object{}
		case "/taskInfo/listJob/page":
			return object{"total": 2, "list": []object{{"taskId": 7, "id": "7_1", "deviceId": "ABC", "status": 2}, {"taskId": 7, "id": "7_2", "deviceId": "foreign"}}}
		case "/taskInfo/job/taskCase/list/7_1":
			return []object{{"id": remoteCase, "taskId": 7, "caseName": "Example", "times": 1, "status": -4}}
		default:
			t.Error("unexpected read", r.URL.Path)
			return nil
		}
	})
	data, err := p.Plans(t.Context(), LocalPaths(t.TempDir()), "", []string{"BOARD"}, url.Values{})
	raw, _ := json.Marshal(data)
	if err != nil || !strings.Contains(string(raw), "Example") || strings.Contains(string(raw), "7_2") || !strings.Contains(string(raw), "执行失败") {
		t.Fatal(err, string(raw))
	}
}

func TestDeclaredScriptChannels(t *testing.T) {
	got := scriptChannels("# case-cli exec --channel ssh\ncase-cli exec --channel uart -- echo example\ncase-cli exec --channel=adb\ncase-cli exec --channel $device\ncase-cli exec --channel 'uart'")
	if fmt.Sprint(got) != "[serial adb]" {
		t.Fatal(got)
	}
}

func TestPlanRoundLogRequiresCompleteEvidence(t *testing.T) {
	start := object{"time": "2025-01-10 10:15:00", "jobId": "91_1", "caseOnlyId": remoteCase, "caseCode": "TC-1", "round": 1, "text": "[TC-1] 开始执行第 1 轮，超时 60s"}
	end := object{"time": "2025-01-10 10:15:10", "jobId": "91_1", "caseOnlyId": remoteCase, "caseCode": "TC-1", "round": 1, "text": "[TC-1] 第 1 轮完成，result=PASS"}
	lines := []object{end, start}
	p := personalFixture(t, func(name string, args object) any {
		if name == "getTaskOverview" {
			return exampleOverview(2)
		}
		return object{"lines": lines, "hasMore": false}
	})
	m := &Mapping{Code: personalCode, serial: "SAMPLE"}
	q := url.Values{"plan_id": {"91"}, "job_id": {"91_1"}, "task_case_id": {fmt.Sprint(remoteCase)}, "round": {"1"}}
	read := func(ok bool) {
		t.Helper()
		data, err := p.PersonalHistory(t.Context(), m, q)
		if err != nil || (data["round_log"] != nil) != ok || ok && data["round_log"].(object)["result"] != "PASS" {
			t.Fatal(data, err)
		}
	}
	read(true)
	q.Set("cursor", "1")
	read(false)
	q.Del("cursor")
	lines = []object{end, end, start}
	read(false)
	lines = []object{end}
	read(false)
	end["jobId"] = "91_2"
	if _, err := p.PersonalHistory(t.Context(), m, q); err == nil {
		t.Fatal("foreign job")
	}
	end["jobId"] = "91_1"
	end["caseOnlyId"] = remoteCase + 1
	if _, err := p.PersonalHistory(t.Context(), m, q); err == nil {
		t.Fatal("foreign case")
	}
}

func TestReceiptLinksRequireMatchingPlatform(t *testing.T) {
	p := &Platform{origin: "https://example.test", fingerprint: "example"}
	result := object{"platform_origin": "example", "platform_task_id": json.Number("91")}
	if p.ReceiptPlanURL(result) != p.origin+"/task/taskdetail?id=91" || p.PersonalPlanURL(result) != "" {
		t.Fatal("lab plan link")
	}
	result["personal"] = true
	if p.ReceiptPlanURL(result) != "" {
		t.Fatal("wrong edition")
	}
	delete(result, "personal")
	delete(result, "platform_origin")
	if p.ReceiptPlanURL(result) != "" {
		t.Fatal("unbound legacy task")
	}
}
