//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationtitanx"
	"decklab/mcp-gateway/internal/teamrounds"
)

// PC scripts execute on the workstation. Keep the owner's exact bytes in
// memory, never in a task receipt or a message sent by the scheduler.
type pcApproval struct {
	platform                             *stationcases.Platform
	binding                              pcBinding
	serial, device, code, digest, script string
	plan                                 int64  // zero for a pre-merge verification
	ref                                  string // task-case ID for a plan, verification UUID otherwise
	rounds                               int
	issued                               map[int]string
	expiry                               *time.Timer
}

type pcApprovals struct {
	mu      sync.Mutex
	worker  pcReport
	active  map[*pcApproval]bool
	pending map[*pcApproval]chan struct{}
}

var (
	pcUUID   = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")
	pcNumber = regexp.MustCompile("^[1-9][0-9]{0,18}$")
	pcJob    = regexp.MustCompile("^[1-9][0-9]{0,18}(_-?[0-9]{1,19})?$")
)

func (a *pcApprovals) add(p *pcApproval) error {
	if p.script == "" || len(p.script) > 60*1024 || strings.ContainsAny(p.script, "\r\x00") ||
		fmt.Sprintf("%x", sha256.Sum256([]byte(p.script))) != p.digest ||
		p.plan == 0 && !pcUUID.MatchString(p.ref) || p.plan != 0 && !pcNumber.MatchString(p.ref) {
		return problem(409, "上位机脚本或执行编号与确认内容不一致")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active == nil {
		a.active = make(map[*pcApproval]bool)
	}
	for active := range a.active {
		if active.ref == p.ref && active.platform.Fingerprint() == p.platform.Fingerprint() {
			return problem(409, "此上位机用例已有待执行的授权")
		}
	}
	p.issued = make(map[int]string)
	a.active[p] = true
	if p.plan == 0 {
		// Plans are revoked when the owning task exits. A verification has
		// no local task, so bound how long it can wait for its first start.
		p.expiry = time.AfterFunc(5*time.Minute, func() { a.remove(p) })
	}
	return nil
}

func (a *pcApprovals) remove(p *pcApproval) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.active, p)
	if p.expiry != nil {
		p.expiry.Stop()
	}
}

// The Edge can be dispatched just before the MCP submission response
// arrives. It may wait for that submission, but cannot use a pending entry.
func (a *pcApprovals) submitting(site *stationcases.Platform, body object, pin *pcBinding) (func(object), func()) {
	if body["action"] != "submit_script" || body["target"] != "pc" || text(body, "board_sn") == "" {
		return nil, func() {}
	}
	script := stationcases.NormalizeShellScript(text(body, "script"))
	p := &pcApproval{platform: site, serial: text(body, "board_sn"), device: text(body, "device_code"),
		code: text(body, "case_code"), script: script, digest: fmt.Sprintf("%x", sha256.Sum256([]byte(script))), rounds: 1}
	ready := make(chan struct{})
	a.mu.Lock()
	if a.pending == nil {
		a.pending = make(map[*pcApproval]chan struct{})
	}
	a.pending[p] = ready
	a.mu.Unlock()
	finish := sync.OnceFunc(func() {
		a.mu.Lock()
		delete(a.pending, p)
		close(ready)
		a.mu.Unlock()
	})
	return func(receipt object) {
		defer finish()
		if receipt["accepted"] == true && receipt["case_code"] == p.code && receipt["content_sha"] == p.digest {
			p.ref = text(receipt, "verify_id")
			if pin != nil {
				p.binding = *pin
			}
			// Failure to authorize a callback cannot undo a remote submission.
			// Keep the original receipt and let the worker report the refusal.
			_ = a.add(p)
		}
	}, finish
}

func (a *pcApprovals) lookup(ctx context.Context, d object, ref string, plan bool) *pcApproval {
	match := func(p *pcApproval) bool {
		return p.serial == d["serial"] && p.device == d["device_code"] && p.code == d["case_code"] && p.digest == d["script_sha256"]
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		a.mu.Lock()
		for p := range a.active {
			if p.ref == ref && (p.plan != 0) == plan && match(p) {
				a.mu.Unlock()
				return p
			}
		}
		var ready chan struct{}
		if !plan {
			for p, done := range a.pending {
				if match(p) {
					ready = done
					break
				}
			}
		}
		a.mu.Unlock()
		if ready == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ready:
		}
	}
}

func (a *pcApprovals) redeem(p *pcApproval, round int, run string) (object, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.binding.actor != "" && !a.worker.confirms(p.serial, p.binding) {
		return nil, problem(409, "当前工位配置或板卡槽位已变化")
	}
	if !a.active[p] || round < 1 || round > p.rounds || p.issued[round] != "" {
		return nil, problem(409, "本轮上位机脚本授权已失效或已使用")
	}
	for _, prev := range p.issued {
		if prev == run {
			return nil, problem(409, "上位机执行编号重复")
		}
	}
	p.issued[round] = run
	if len(p.issued) == p.rounds {
		delete(a.active, p)
		if p.expiry != nil {
			p.expiry.Stop()
		}
	}
	return object{"ok": true, "run_id": run, "script_sha256": p.digest, "script": p.script}, nil
}

func (s *Station) personalPCScript(r request) (object, error) {
	d := r.data
	if !caseAgent.MatchString(r.actor) || r.owner || r.connection != "" ||
		!r.only("device_code", "case_code", "job_id", "round", "case_only_id", "run_id", "script_sha256", "runner") {
		return nil, problem(403, "此操作仅供本机 TitanX 执行器使用")
	}
	round, err := intField(d, "round", 0, 1, teamrounds.ScriptLimit)
	job, run, runner := text(d, "job_id"), text(d, "run_id"), text(d, "runner")
	ref, plan := job, false
	if _, plan = d["case_only_id"]; plan {
		ref = text(d, "case_only_id")
	}
	if err != nil || round == 0 || !pcUUID.MatchString(run) || !stationtask.ValidDigest(text(d, "script_sha256")) ||
		plan && (!pcNumber.MatchString(ref) || !pcJob.MatchString(job)) || !plan && (!pcUUID.MatchString(job) || round != 1) ||
		runner != "adb" && runner != "ssh" && runner != "uart" {
		return nil, problem(400, "上位机执行信息不完整")
	}
	v, err := r.target(s)
	if err != nil {
		return nil, err
	}
	proof, err := r.proof()
	if err != nil || proof == nil || !v.live() || text(d, "key") == "" || v.serial() == "" ||
		d["serial"] != v.serial() || d["connection_id"] != v.connection() {
		return nil, problem(409, "请核对本次上位机任务的板卡连接和整板预约")
	}
	p := s.pcCases.lookup(r.ctx, d, ref, plan)
	lease := stationtask.LeaseRequest{Action: "check", Required: true, Serial: v.serial(), Actor: r.actor, ClientID: r.client, Proof: proof}
	if p == nil && plan {
		return s.publishedPCScript(r, v, lease, stationcases.PCDispatch{
			Job: job, Ref: ref, Code: text(d, "case_code"), Digest: text(d, "script_sha256"), Round: int(round),
		})
	}
	if p == nil {
		return nil, problem(403, "请在 DeckLab 确认本次上位机脚本和目标板卡")
	}
	mapping, err := p.platform.LocalPersonalMapping(s.config.workbench, v.serial())
	if err != nil || mapping == nil || mapping.Code != p.device {
		return nil, problem(409, "当前工位配置或板卡槽位已变化")
	}
	if plan {
		if err := p.platform.MatchesPCJob(r.ctx, p.plan, job, mapping); err != nil {
			return nil, problem(409, "无法确认本次上位机作业和原计划的对应关系")
		}
	}
	if p.binding.actor != "" {
		b, valid := s.currentPCWorker(r.ctx, p.platform, p.serial, p.device)
		if !valid || b != p.binding || b.actor != r.actor || b.connection != v.connection() {
			return nil, problem(409, "当前工位配置或板卡槽位已变化")
		}
	}
	worker := stationtitanx.Station{Workbench: s.config.workbench}
	if !worker.PersonalWorker(r.ctx, s.grants, r.actor, p.serial, p.device, p.platform.Fingerprint()) || !s.current(v) {
		return nil, problem(403, "当前执行器与个人工位或板卡不匹配")
	}
	if _, err := s.registry.Lease(r.ctx, lease); err != nil {
		return nil, err
	}
	return s.pcCases.redeem(p, int(round), run)
}

// A published plan may start at the platform UI with no local approval.
// Only the configured Edge, using its own current reservation, can redeem
// the exact reviewed version. Generic maintainer grants are insufficient.
func (s *Station) publishedPCScript(r request, v view, lease stationtask.LeaseRequest, d stationcases.PCDispatch) (object, error) {
	site, err := s.casePlatform(nil)
	denied := problem(403, "当前执行器与个人工位或板卡不匹配")
	if err != nil || site == nil || !site.Personal() || v.byPort() {
		return nil, denied
	}
	device := text(r.data, "device_code")
	b, ok := s.currentPCWorker(r.ctx, site, v.serial(), device)
	if !ok || b.actor != r.actor || b.key != text(r.data, "key") || b.connection != v.connection() {
		return nil, denied
	}
	m, err := site.LocalPersonalMapping(s.config.workbench, v.serial())
	if err != nil || m == nil || m.Code != device {
		return nil, denied
	}
	if _, err := s.registry.Lease(r.ctx, lease); err != nil {
		return nil, err
	}

	script, err := site.PublishedPCScript(r.ctx, m, d)
	if err != nil {
		return nil, caseError(err)
	}
	if script == "" || len(script) > 60*1024 || strings.ContainsAny(script, "\r\x00") {
		return nil, problem(409, "上位机脚本格式或大小不受支持")
	}
	current, ok := s.currentPCWorker(r.ctx, site, v.serial(), device)
	if !ok || current != b || !s.current(v) {
		return nil, denied
	}
	lease.Action, lease.ConnectionID = "titanx-pc-round", b.connection
	lease.PCRound = &stationtask.PCRound{Origin: site.Fingerprint(), PlanID: d.PlanID(), JobID: d.Job, CaseRef: d.Ref, CaseCode: d.Code, Round: d.Round, Digest: d.Digest}
	if _, err = s.registry.Lease(r.ctx, lease); err != nil {
		return nil, err
	}
	return object{"ok": true, "run_id": text(r.data, "run_id"), "script_sha256": d.Digest, "script": script}, nil
}
