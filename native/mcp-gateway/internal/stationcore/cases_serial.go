//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

// Resolve a saved Shell definition by revision. A port is deliberately not
// a board-test target. No ADB connection, board credentials or TitanX plan
// may follow an unverified attachment.
func (j *job) serialCase() (object, error) {
	r, v := j.r, j.target
	if !((r.owner || r.caseMember) && r.actor == "web" && r.connection == "" || r.portMaintainer() && caseAgent.MatchString(r.actor)) || r.share != "" {
		return nil, problem(403, "串口用例需要工位主用户或当前接口的维护权限")
	}
	id := text(r.data, "serial_case")
	revision, err := intField(r.data, "revision", 0, 1, math.MaxInt64)
	_, hasLease := r.data["execution_lease"]
	if !r.only("serial_case", "revision") || hasLease || strings.HasPrefix(id, "pc-") || id == "" || err != nil || revision < 1 {
		return nil, problem(400, "请选择已保存的 Shell 用例版本")
	}
	if !v.byPort() || v.serial() != "" || r.data["serial"] != "" || v.key() != text(r.data, "key") ||
		v.connection() != text(r.data, "connection_id") {
		return nil, problem(409, "请选择接口模式的当前串口连接")
	}
	j.admission.Port = v.portTarget()
	j.admission.SerialCaseMaintainer = !r.owner && !r.caseMember
	report := &stationtask.SerialCaseReport{ID: id, Revision: revision}
	j.prepare = func(j *job) error {
		reply, err := j.s.registry.CaseLibrary(j.r.ctx, stationtask.LibraryRequest{Action: "lookup", ID: &id, Revision: &revision})
		if err != nil {
			return err
		}
		item := reply.Case
		if item == nil || item.Timeout < 1 || item.Timeout > 180 || json.Unmarshal(item.Commands, &report.Steps) != nil {
			return problem(409, "已保存的用例内容无效")
		}
		if len(report.Steps) == 0 {
			report.Steps = []stationtask.SerialCaseStep{{Command: item.Script}}
		}
		report.Name, report.Timeout = item.Name, item.Timeout
		return nil
	}
	j.run = func(j *job) error {
		label := fmt.Sprintf("Shell · %s (v%d)", report.Name, report.Revision)
		return j.runSerial(label, time.Duration(report.Timeout)*time.Second, &commandInput{}, report)
	}
	return object{"kind": j.kind, "serial_case": id, "revision": revision, "key": v.key(), "serial": "", "connection_id": v.connection()}, nil
}

func finishSerialStep(step *stationtask.SerialCaseStep, data string, code int) error {
	finished := epoch()
	step.Finished, step.Exit = &finished, &code
	step.Stdout, step.Truncated = data[:min(4096, len(data))], max(0, len(data)-4096)
	if step.Expected != "" {
		matched := strings.Contains(data, step.Expected)
		step.Matched = &matched
	}
	if code != 0 {
		return problem(409, "串口用例命令退出码非零")
	}
	if !step.Passed() {
		return problem(409, "串口用例未找到预期输出")
	}
	return nil
}
