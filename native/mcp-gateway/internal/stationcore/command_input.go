//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/sha256"
	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/hex"
	"io"
	"strings"
)

type commandInput struct {
	owner   stationartifact.Owner
	file    *stationartifact.Record
	jobInfo object
}

func (j *job) commandInput(doc object, remote bool) (*commandInput, error) {
	r := j.r
	serial := j.target.serial()
	in := &commandInput{owner: stationartifact.Owner{Actor: r.actor, Serial: &serial}}
	a := &stationtask.CommandOptions{}
	if value, exists := r.data["titanx"]; exists {
		m, ok := value.(object)
		if !ok {
			return nil, problem(400, "无效的 TitanX 命令关联")
		}
		t := &stationtask.CommandOrigin{JobID: text(m, "job_id"), CommandID: text(m, "command_id"), CaseCode: text(m, "case_code")}
		for k := range m {
			switch k {
			case "job_id", "command_id":
			case "case_code":
				if t.CaseCode == "" {
					return nil, problem(400, "无效的 TitanX 用例编号")
				}
			case "round":
				n, e := intField(m, k, 0, 1, 1000000)
				if e != nil {
					return nil, e
				}
				round := int(n)
				t.Round = &round
			default:
				return nil, problem(400, "无效的 TitanX 命令关联")
			}
		}
		if !t.Valid() {
			return nil, problem(400, "无效的 TitanX 作业、命令或用例编号")
		}
		in.jobInfo = m
		j.commandLog = &commandLog{}
		doc["titanx"] = m
		a.TitanX = t
	}
	if _, ok := r.data["stdin_artifact"]; ok {
		id := text(r.data, "stdin_artifact")
		if id == "" {
			return nil, problem(400, "命令输入需要已暂存的文件")
		}
		file, e := j.s.artifacts.Get(r.ctx, id, in.owner)
		if e != nil {
			return nil, e
		}
		if file.Direction != "upload" || file.SHA256 == "" || file.Size > stationartifact.ChunkLimit {
			return nil, problem(409, "命令输入需要已封存且不超过 1 MiB 的上传文件")
		}
		in.file = file
		doc["stdin_sha256"] = file.SHA256
		a.Input = &stationtask.CommandSource{ID: file.ID, Size: &file.Size, SHA256: file.SHA256}
	}
	if remote && (a.Input != nil || a.TitanX != nil) {
		j.admission.Remote = a
	}
	return in, nil
}
func (in *commandInput) annotate(receipt object, remote bool) {
	if in.jobInfo != nil {
		receipt["titanx"] = in.jobInfo
	}
	if file := in.file; remote && file != nil {
		receipt["stdin_size"], receipt["stdin_sha256"] = file.Size, file.SHA256
		if file.Name == "titanx-case-command" {
			receipt["stdin_role"] = "command"
		}
	}
}

// Pre-read bounded command input into an immutable buffer. Neither a stale
// reference nor a changed file may be sent after the digest check.
func (in *commandInput) read(j *job, receipt object) ([]byte, error) {
	f := in.file
	row, source, e := j.s.artifacts.Read(j.ctx, f.ID, in.owner, j.id)
	if e != nil {
		return nil, e
	}
	defer source.Close()
	if row.State != "claimed" || row.Size != f.Size || row.SHA256 != f.SHA256 {
		return nil, problem(409, "命令输入文件发生变化")
	}
	data, e := io.ReadAll(io.LimitReader(source, stationartifact.ChunkLimit+1))
	sum := sha256.Sum256(data)
	if e != nil || int64(len(data)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
		return nil, problem(409, "命令输入文件校验失败")
	}
	if receipt["stdin_role"] == "command" || f.Name == "titanx-case-script" && strings.HasPrefix(text(receipt, "command"), "file='/tmp/shell-cases/") {
		receipt["script_preview"] = string([]rune(string(data[:min(len(data), 65536)])))
	}
	return data, nil
}
func (in *commandInput) finish(j *job, consumed bool) error {
	if j.s.registry.Lost() {
		return stationtask.ErrRegistryLost
	}
	return j.s.artifacts.Finish(context.WithoutCancel(j.ctx), in.file.ID, j.id, consumed)
}
