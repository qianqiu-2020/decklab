package stationcases

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// The lab API exposes assignments separately. Fetch cases only for matched
// jobs, never by plan ID (a plan may span many unrelated workstations).
func (r planReader) labJobs(tid int64, row object) (object, []object, error) {
	codes := slices.Sorted(maps.Keys(r.boards))
	_, jobs, err := readPlanJobs(tid, func(page int64) (object, error) {
		data, err := r.one(r.ctx, "/taskInfo/listJob/page", object{"taskId": tid, "pageNo": page, "pageSize": 100, "deviceIds": codes})
		if err != nil {
			return nil, err
		}
		items, err := objects(data["list"])
		if err != nil {
			return nil, err
		}
		for _, job := range items {
			if number(job["taskId"]) != tid {
				return nil, invalid
			}
			job["jobId"], job["deviceCode"] = job["id"], job["deviceId"]
		}
		return object{"taskId": json.Number(fmt.Sprint(tid)), "jobs": data["list"], "jobTotal": data["total"]}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	targets, err := r.many(r.ctx, fmt.Sprintf("/taskInfo/taskDevice/list/%d", tid), nil)
	if err != nil {
		return nil, nil, err
	}
	devices := []any{}
	for _, target := range targets {
		if target["taskId"] != nil && number(target["taskId"]) != tid {
			return nil, nil, invalid
		}
		devices = append(devices, target["deviceId"])
	}
	for _, job := range jobs {
		if r.boards[str(job["deviceCode"])] == "" {
			continue
		}
		cases, err := r.many(r.ctx, "/taskInfo/job/taskCase/list/"+str(job["jobId"]), nil)
		if err != nil {
			return nil, nil, err
		}
		job["statusName"] = labJobStates[number(job["status"])]
		list := []any{}
		for _, item := range cases {
			if number(item["taskId"]) != tid {
				return nil, nil, invalid
			}
			item["caseOnlyId"], item["statusName"] = item["id"], labCaseStates[number(item["status"])]
			list = append(list, item)
		}
		job["cases"] = list
	}
	config := object{"deviceCodes": devices, "createTime": row["createTime"], "startTime": row["startTime"], "endTime": row["endTime"], "projectName": row["projectName"]}
	return object{"taskName": row["name"], "status": row["status"], "statusName": labPlanStates[number(row["status"])], "isPass": row["isPass"], "config": config}, jobs, nil
}

var labPlanStates = map[int64]string{-3: "已中断", -2: "已取消", -1: "取消中", 0: "待执行", 1: "运行中", 2: "已完成"}
var labJobStates = map[int64]string{-6: "刷机失败", -5: "执行超时", -4: "等待超时", -3: "已中断", -2: "已取消", -1: "失败", 0: "等待中", 1: "运行中", 2: "已完成"}
var labCaseStates = map[int64]string{-6: "已取消", -5: "执行超时", -4: "执行失败", -3: "刷机失败", -2: "无匹配设备", -1: "未知异常", 0: "待执行", 1: "等待设备", 2: "运行中", 3: "执行成功", 4: "非自动化用例", 5: "已调度待执行", 6: "未执行"}
