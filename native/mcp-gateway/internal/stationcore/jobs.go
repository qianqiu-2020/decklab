//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

type jobPool struct {
	mu      sync.Mutex
	active  map[string]*job
	closing bool
	done    sync.WaitGroup
}

// A TitanX monitor waits for a remote plan. Its Edge may need to submit
// commands here before the plan can finish. Charge each class separately,
// keeping both bounded and in the same cancellation and shutdown registry.
// The caller holds p.mu until journal admission and publication are complete.
func (p *jobPool) capacity(monitor bool) (active, limit int) {
	for _, other := range p.active {
		if other.teamMonitor == monitor {
			active++
		}
	}
	return active, 4
}

// One job outlives the HTTP request that created it. Its only durable state
// is the original task journal. Cancellation never submits another command.
type job struct {
	// Specialized journals reserve their own resources atomically. They
	// share this pool, cancellation and actor revocation with board jobs.
	accept               func(*job, stationtask.WorkerCapacity) (stationtask.Accepted, error)
	settled              chan error
	selection            *storageWorkspace
	stageUpload          func(request) (int, object, error)
	verify               *stationflash.Verification
	boardControl         *hardwareRoute
	download             *controlledDownload
	transfer             *stationtask.TransferAdmission
	commandLog           *commandLog
	leaseExpires         time.Time
	transportUnavailable bool // positively known before command dispatch
	automatic            bool
	teamMonitor          bool
	afterFlash           *diskAttempt
	temporaryLease       bool
	prepare              func(*job) error
	s                    *Station
	r                    request
	target               view
	ctx                  context.Context
	stop                 context.CancelFunc
	writingStorage       bool // guarded by s.jobs.mu
	id, kind             string
	admission            stationtask.Admission
	run                  func(*job) error
	stages               []object
}

func (p *jobPool) close() {
	p.mu.Lock()
	p.closing = true
	for _, j := range p.active {
		j.stop()
	}
	p.mu.Unlock()
	p.done.Wait()
}
func (p *jobPool) abortActor(actor string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, j := range p.active {
		if j.r.actor == actor {
			j.stop()
		}
	}
}

var unsafeTaskCancel = problem(409, "设备写入已派发，无法安全取消。请继续查询原任务，勿重复写入。")

// A progress event can lag the physical write. Serialize the dispatch
// boundary with both the durable cancellation and its context signal.
// Never hold the pool lock while running or waiting for the executor.
func (j *job) beginStorageWrite() error {
	p := &j.s.jobs
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := j.ctx.Err(); err != nil {
		return err
	}
	j.writingStorage = true
	return nil
}

func (j *job) endStorageWrite() {
	j.s.jobs.mu.Lock()
	j.writingStorage = false
	j.s.jobs.mu.Unlock()
}

func (s *Station) requestCancellation(r request, id string) error {
	p := &s.jobs
	p.mu.Lock()
	defer p.mu.Unlock()
	j := p.active[id]
	if j != nil && j.writingStorage {
		return unsafeTaskCancel
	}
	changed, err := s.registry.Queue(r.ctx, stationtask.QueueRequest{Operation: "cancel", TaskID: id, Requester: r.actor})
	if err == nil && changed && j != nil {
		j.stop()
	}
	return err
}

type operation struct {
	id, kind, actor string
	start           time.Time
	timeout         time.Duration
	ctx             context.Context
	stop            context.CancelFunc
}

func (a *attachment) begin(ctx context.Context, stop context.CancelFunc, kind, actor string, timeout time.Duration) func() {
	op := &operation{randomID(), kind, actor, time.Now(), timeout, ctx, stop}
	a.operation.Store(op)
	return func() { a.operation.CompareAndSwap(op, nil) }
}
func (a *attachment) status() object {
	if a == nil {
		return nil
	}
	op := a.operation.Load()
	if op == nil {
		return nil
	}
	return object{"id": op.id, "kind": op.kind, "actor": op.actor, "connection_id": a.id, "started": float64(op.start.UnixNano()) / 1e9, "remaining": max(0, (op.timeout - time.Since(op.start)).Seconds()), "cancelled": op.ctx.Err() != nil}
}

func (p *jobPool) stopOperation(a *attachment, op *operation) error {
	// An exclusive serial helper also exposes the terminal stop button.
	// It must observe the same dispatch boundary as task-cancel.
	if op.kind == "hardware-flash" {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, j := range p.active {
			if j.kind == op.kind && j.target.a == a && j.writingStorage {
				return unsafeTaskCancel
			}
		}
	}
	op.stop()
	return nil
}

func (s *Station) cancelOperation(r request) (object, error) {
	v, e := r.target(s)
	if e != nil {
		return nil, e
	}
	if !v.live() {
		return nil, problem(404, "operation no longer active")
	}
	op := v.a.operation.Load()
	if op == nil || op.id != text(r.data, "id") {
		return nil, problem(404, "operation no longer active")
	}
	if op.actor != r.actor && r.actor != "web" {
		return nil, problem(403, "operation belongs to another actor")
	}
	if e = s.jobs.stopOperation(v.a, op); e != nil {
		return object{"code": "unsafe-task-cancel"}, e
	}
	if v.serial() != "" {
		_, e = s.registry.Terminal(r.ctx, stationtask.TerminalRequest{Action: "event", Event: r.path, Actor: r.actor, Serial: v.serial(), Detail: op.id})
	}
	return object{"ok": true}, e
}
func taskKinds() []string {
	return []string{"serial-command", "adb-command", "ssh-command", "identify", "ssh-connect", "adb-connect", "ssh-enable", "file-upload", "file-download", "file-copy", "hardware-reset", "hardware-enter-download", "hardware-power-on", "hardware-power-off", "hardware-wake", "hardware-driver", "hardware-flash", "image-prepare", "image-download", "flash-preview", "flash", "ram-boot", "nor-backup", "desktop-input", "board-test", "serial-rescue"}
}

var (
	taskID         = regexp.MustCompile(`^[a-f0-9]{24}$`)
	requestPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)
	clientPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{0,80}$`)
)

func (r request) only(allowed ...string) bool {
	for k := range r.data {
		switch k {
		case "actor", "client_id", "key", "serial", "connection_id", "execution_lease", "kind", "request_id":
			continue
		}
		if !slices.Contains(allowed, k) {
			return false
		}
	}
	return true
}
func (s *Station) submit(r request) (object, error) {
	id, kind := text(r.data, "request_id"), text(r.data, "kind")
	if value, set := r.data["login_os"]; set {
		hint, ok := value.(string)
		if kind != "identify" || !ok || !stationshell.LoginOS(hint) || id == "" || text(r.data, "connection_id") == "" || !r.only("login_os") {
			return nil, problem(400, "login_os requires a standard identification on the current serial connection and a request ID")
		}
		if !r.owner && r.maintainerScope != "all" {
			return nil, problem(403, "selecting a serial login system requires the owner or an all-device maintainer")
		}
	}
	// Reject a mismatched channel before any specialized task can resolve
	// hardware, stage an artifact or probe another transport.
	if proof, ok := r.data["execution_lease"].(object); ok && proof["channel"] != nil {
		if _, err := r.proof(); err != nil {
			return nil, err
		}
	}
	if value, present := r.data["command_session"]; present {
		if _, valid := value.(bool); !valid || (kind != "serial-command" && kind != "adb-command" && kind != "ssh-command") || r.data["serial_case"] != nil {
			return nil, problem(400, "command_session requires a serial, ADB or SSH command")
		}
	}
	if value, present := r.data["new_session"]; present {
		if _, valid := value.(bool); !valid || kind != "ssh-connect" || id == "" || text(r.data, "connection_id") == "" || text(r.data, "serial") == "" {
			return nil, problem(400, "new_session requires ssh-connect, a request ID and an identified attachment")
		}
	}
	if kind == "board-test" {
		return s.submitCase(r)
	}
	if r.share != "" && (kind != "adb-connect" || r.actor != "web") {
		return nil, problem(403, "invalid shared terminal")
	}
	if hardwareKind(kind) {
		return s.submitHardware(r)
	}
	if kind == "file-upload" || kind == "file-download" || kind == "file-copy" {
		return s.submitTransfer(r)
	}
	var digest string
	if isTerminalJob(kind) || kind == "ssh-enable" {
		if _, ok := r.data["request_id"]; !ok {
			if _, keySetup := r.data["ssh_key_action"]; kind == "ssh-enable" && keySetup {
				return nil, problem(400, "配置 SSH 免密登录需要请求编号")
			}
			id = randomID()
			r.data["request_id"] = id
		}
		if original, ok := r.data["recover_from"]; ok {
			src, _ := original.(string)
			if !r.owner || kind != "adb-connect" || !taskID.MatchString(src) {
				return nil, problem(403, "无效的 ADB 恢复请求")
			}
			id = "adb-recovery-" + src
			r.data["request_id"] = id
		}
	}
	if kind == "identify" {
		if !(r.owner && r.actor == "web") && !(r.boardMaintainer() && caseAgent.MatchString(r.actor) && r.connection == "" &&
			text(r.data, "connection_id") != "" && r.only("login_os") && (r.maintainerScope == "all" || text(r.data, "serial") != "")) {
			return nil, problem(403, "Identification requires the owner or a board maintainer on the current connection")
		}
		if !r.only("init_boot_marker", "association", "login_os") {
			return nil, problem(400, "invalid identification parameters")
		}
		if _, exists := r.data["request_id"]; !exists {
			id = randomID()
			if r.data["init_boot_marker"] == true {
				id = markerRequestID(text(r.data, "serial"), text(r.data, "connection_id"))
			}
			r.data["request_id"] = id
		}
	}
	if !requestPattern.MatchString(id) || !clientPattern.MatchString(r.client) {
		return nil, problem(400, "invalid request or client ID")
	}
	// A previously pending attachment may have acquired its final label.
	// Resolve its immutable request before looking up the mutable directory.
	if kind == "serial-rescue" && (r.path != "rescue" || !r.owner || r.actor != "web") {
		return nil, problem(400, "invalid serial rescue route")
	}
	if kind == "identify" || kind == "serial-rescue" || isTerminalJob(kind) {
		var err error
		doc := r.operationInput()
		if kind == "serial-rescue" {
			doc = object{"kind": kind, "mode": "rebind", "serial": text(r.data, "serial"), "connection_id": text(r.data, "connection_id")}
		}
		digest, err = s.registry.Digest(r.ctx, doc)
		if err != nil {
			return nil, err
		}
		prior, err := s.registry.Match(r.ctx, stationtask.Prior{RequestID: id, Actor: r.actor, Kind: kind, InputDigest: digest})
		if err != nil {
			return nil, err
		}
		if prior != nil {
			return s.readJob(r, *prior)
		}
	}
	v, e := r.target(s)
	if e != nil {
		return nil, e
	}
	j := &job{s: s, r: r, target: v, kind: kind}
	a := &j.admission
	a.Actor, a.ClientID, a.Serial, a.ConnectionID, a.Kind, a.RequestID = r.actor, r.client, v.serial(), v.connection(), kind, id
	a.Proof, e = r.proof()
	if e != nil {
		return nil, e
	}
	channel := ""
	if a.Proof != nil {
		channel = a.Proof.Channel
	}
	var doc object
	switch kind {
	case "serial-command":
		doc, e = j.serialCommand()
	case "adb-command", "ssh-command":
		doc, e = j.remoteCommand()
	case "identify":
		e = j.identify()
	case "serial-rescue":
		e = j.prepareRescue()
	case "ssh-enable":
		if !r.owner {
			return nil, problem(403, "只有主访问身份可以启用 SSH")
		}
		_, keySetup := r.data["ssh_key_action"]
		if !keySetup && !r.only() {
			return nil, problem(400, "invalid SSH enable request")
		}
		if !v.live() || v.serial() == "" || text(r.data, "serial") != v.serial() {
			return nil, problem(409, "启用 SSH 需要已识别且在线的原串口连接")
		}
		doc = r.operationInput()
		j.run = (*job).enableSSH
		if keySetup {
			if err := j.configureBoardKey(); err != nil {
				return nil, err
			}
		}
		j.temporaryLease = (keySetup || r.path == "ssh-enable") && a.Proof == nil
	case "ssh-connect", "adb-connect":
		e = j.terminalJob()
	default:
		return nil, problem(400, "invalid task kind")
	}
	if e != nil {
		return nil, e
	}
	if r.data["command_session"] == true {
		if a.Proof == nil || a.Serial == "" || a.ConnectionID == "" || v.byPort() {
			return nil, problem(423, "命令会话需要当前已识别板卡的执行占用")
		}
		a.CommandSession = true
		// Pin the idempotency key to this reservation, never its token.
		doc["command_session"] = object{"id": a.Proof.ID, "generation": a.Proof.Generation}
	}
	if channel != "" {
		doc["channel_lease"] = object{"channel": channel, "id": a.Proof.ID, "generation": a.Proof.Generation}
	}
	a.InputDigest = digest
	if digest == "" {
		a.InputDigest, e = s.registry.Digest(r.ctx, doc)
		if e != nil {
			return nil, e
		}
		match := stationtask.Prior{Actor: r.actor, RequestID: id, InputDigest: a.InputDigest}
		if kind != "serial-command" && kind != "adb-command" && kind != "ssh-command" {
			match.Kind = kind
		}
		prior, e := s.registry.Match(r.ctx, match)
		if e != nil {
			return nil, e
		}
		if prior != nil {
			return s.readJob(r, *prior)
		}
	}
	if !v.live() || !s.current(v) || v.connection() != text(r.data, "connection_id") {
		return nil, problem(409, "board connection changed")
	}
	if (kind == "adb-command" || kind == "adb-connect") && !s.config.ADB.Ready() {
		return nil, problem(503, "本工位缺少 ADB 工具，请安装包含平台工具的工位包")
	}
	// Direct transfers own the UART. An independent remote command uses
	// its own stream. A fallback UART identity probe still takes a.write.
	independent := stationlease.SharedChannel(channel) && kind == channel+"-command"
	if v.a.transfer.Load() != nil && !independent {
		return nil, problem(423, "file transfer in progress")
	}
	remoteTerminal := v.b != nil && (kind == "ssh-connect" || kind == "adb-connect")
	if own := v.a.input.owner(); !remoteTerminal && (channel == "" || channel == "serial") && own != nil && !r.owns(own) {
		return nil, problem(423, "serial input already owned")
	}
	// Reserve before discovering the identity channel, without blocking the
	// job pool. An accepted worker takes over the release in execute.
	if j.temporaryLease {
		if e = j.acquireTemporaryLease(); e != nil {
			return nil, e
		}
		defer func() {
			if j.id == "" {
				j.releaseTemporaryLease()
			}
		}()
	}
	if j.prepare != nil {
		if channel == "ssh" || channel == "adb" {
			// A release must not invalidate the proof midway through the
			// pre-admission identity probe. Renewal takes no input gate.
			unlock, err := v.a.prepareRemote(channel, a.Proof.Generation)
			if err != nil {
				return nil, err
			}
			defer unlock()
		}
		if e = j.prepare(j); e != nil {
			if j.transportUnavailable {
				return object{"code": "transport-unavailable", "outcome": "not-issued"}, e
			}
			return nil, e
		}
	}
	id, e = j.launch()
	if e != nil {
		return s.taskConflict(r, stationtask.BlockingTask(e), e)
	}
	return s.readJob(r, id)
}

func (j *job) launch() (string, error) {
	p := &j.s.jobs
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing || j.s.ctx.Err() != nil {
		return "", problem(503, "collector is stopping")
	}
	if p.active == nil {
		p.active = make(map[string]*job)
	}
	j.admission.Active, j.admission.Limit = p.capacity(j.teamMonitor)
	if err := j.s.grants.CheckActor(j.r.ctx, j.r.actor, j.r.generation); err != nil {
		return "", err
	}
	var result stationtask.Accepted
	var e error
	if j.accept != nil {
		j.verify = new(stationflash.Verification)
		result, e = j.accept(j, stationtask.WorkerCapacity{Active: j.admission.Active, Limit: j.admission.Limit})
	} else if j.transfer != nil {
		j.transfer.Active, j.transfer.Limit = j.admission.Active, j.admission.Limit
		result, e = j.s.registry.AdmitTransfer(j.r.ctx, *j.transfer)
	} else {
		result, e = j.s.registry.Admit(j.r.ctx, j.admission)
	}
	if e != nil || result.Replayed {
		return result.TaskID, e
	}
	j.id = result.TaskID
	jobCtx, finish := stationowner.WithTask(j.s.ctx, j.s.config.Base, j.id)
	j.ctx, j.stop = context.WithCancel(jobCtx)
	j.r.ctx = j.ctx
	p.active[j.id] = j
	p.done.Add(1)
	go j.execute(finish)
	return j.id, nil
}

// A slot or USB-only identification launches the EEPROM reader in its
// parent's job, even though the USB holds belong to the reader's receipt.
func (s *Station) requireStopped(task *stationtask.TaskReceipt) error {
	id := task.ID
	if task.Kind == "flash-inspect" {
		var reader struct {
			Marker string `json:"native_eeprom"`
			Parent string `json:"parent_task_id"`
		}
		if json.Unmarshal(task.Flash, &reader) == nil && reader.Marker == "native-flash-eeprom-read-v1" && reader.Parent != "" {
			id = reader.Parent
		}
	}
	s.jobs.mu.Lock()
	active := s.jobs.active[id] != nil
	s.jobs.mu.Unlock()
	if active {
		return problem(409, "task worker is still active; cancel it first")
	}
	if err := stationowner.TaskStopped(s.config.Base, id); err != nil {
		if errors.Is(err, stationowner.ErrBusy) {
			return problem(409, "原任务的执行程序仍在运行，请等它退出后再确认。")
		}
		return problem(503, "无法确认原任务的执行程序是否已退出，请稍后再试。")
	}
	return nil
}

// Share a blocking task ID only with callers who can inspect its receipt.
func (s *Station) taskConflict(r request, id string, e error) (object, error) {
	if id != "" {
		if _, access := s.readJob(r, id); access == nil {
			return object{"blocking_task_id": id}, e
		}
	}
	return nil, e
}

func (s *Station) readJob(r request, id string) (object, error) {
	q := stationtask.ReceiptQuery{TaskID: &id, Actor: r.actor, HideBatches: !r.owner, ConnectionScope: r.connection != "", ConnectionID: optional(r.connection), Serial: optional(text(r.data, "serial"))}
	result, e := s.registry.Receipt(r.ctx, q)
	if e != nil {
		return nil, e
	}
	if result.Status != 200 {
		return nil, problem(result.Status, result.Detail)
	}
	return object{"task": result.Task}, nil
}
func (s *Station) cancelTask(r request) (object, error) {
	id := text(r.data, "id")
	if id == "" {
		return nil, problem(400, "missing task ID")
	}
	current, e := s.readJob(r, id)
	if e != nil {
		return nil, e
	}
	task := current["task"].(*stationtask.TaskReceipt)
	if task.CommandSessionID != "" && task.State != "running" && task.State != "queued" {
		return current, nil
	}
	if e = s.requestCancellation(r, id); e != nil {
		if errors.Is(e, unsafeTaskCancel) {
			return object{"code": "unsafe-task-cancel"}, e
		}
		// The command may have finished and been archived between the read
		// and cancellation. Re-read that ID, never the next active command.
		var failure *stationtask.QueueFailure
		if task.CommandSessionID != "" && errors.As(e, &failure) && failure.Status == 404 {
			return s.readJob(r, id)
		}
		return nil, e
	}
	return s.readJob(r, id)
}

func (j *job) execute(finish func()) {
	p := &j.s.jobs
	defer p.done.Done()
	defer func() { j.stop(); p.mu.Lock(); delete(p.active, j.id); p.mu.Unlock() }()
	defer finish()
	defer j.releaseTemporaryLease()
	if j.accept != nil {
		err := j.run(j)
		if j.settled != nil {
			j.settled <- err
		}
		return
	}
	durable := context.WithoutCancel(j.ctx)
	started, err := j.s.registry.Queue(durable, stationtask.QueueRequest{TaskID: j.id, Operation: "claim", TracksOutcome: true})
	if err != nil {
		// Claim was submitted, but cannot safely be repeated. Stop this owner so
		// startup recovery can reconcile the original persistent task.
		j.s.registry.Fence()
		return
	}
	if !started {
		return
	}
	if err = j.ctx.Err(); err == nil {
		err = j.run(j)
	}
	if err == nil || j.s.registry.Lost() {
		return
	}
	// The journal only receives public errors. Transport failures may include
	// addresses, credentials or command text and never go into task history.
	var q stationtask.Transition
	q.TaskID, q.Event, q.Entered, q.Cancelled = j.id, "fail", true, j.ctx.Err() != nil
	q.Error = "operation failed; inspect the original task and terminal"
	var failure *stationtask.QueueFailure
	if errors.As(err, &failure) {
		q.Error = failure.Detail
	}
	if q.Cancelled {
		q.Error = "task cancelled"
	}
	var e error
	if j.transfer != nil {
		var failure stationtask.TransferTransition
		failure.Event, failure.TaskID, failure.Entered, failure.Cancelled, failure.Error = "fail", j.id, true, q.Cancelled, q.Error
		failure.CleanupUnknown = errors.Is(err, errTransferCleanupUnknown)
		_, e = j.s.registry.ChangeTransfer(durable, failure)
	} else {
		j.configure(&q)
		_, e = j.s.registry.Change(durable, q)
	}
	if e != nil {
		// Do not release the held resources or dispatch past a missing final record.
		j.s.registry.Fence()
	}
}
func (j *job) configure(q *stationtask.Transition) {
	q.ShellCase = j.kind == "board-test"
	q.SerialRescue = j.kind == "serial-rescue"
	q.TaskID = j.id
	q.Control = j.boardControl != nil
	if isTerminalJob(j.kind) {
		q.TerminalOpen = true
		q.Error = ""
	}
	if j.kind == "identify" || q.Event == "slot-binding" {
		q.TerminalOpen = false
		q.Identify = true
		if q.Event != "fail" || !stationtask.IdentifyError(q.Error) {
			q.Error = ""
		}
	}
	if q.Event == "issue" || q.Event == "stage-input" || q.Event == "discard-input" {
		q.Proof = j.admission.Proof
	}
}
func (j *job) change(event string, result object, outcome string) error {
	return j.changeWithArtifact(event, result, outcome, "")
}
func (j *job) changeWithArtifact(event string, result object, outcome, artifact string) error {
	var q stationtask.Transition
	q.ArtifactID = artifact
	q.Event, q.Outcome = event, outcome
	j.configure(&q)
	var e error
	if result != nil {
		q.Result, e = json.Marshal(result)
		if e != nil {
			return e
		}
	}
	ok, e := j.s.registry.Change(context.WithoutCancel(j.ctx), q)
	if e != nil {
		return e
	}
	if !ok {
		return problem(409, "task changed before dispatch")
	}
	return nil
}
func (j *job) stage(phase string) error {
	if isTerminalJob(j.kind) {
		return j.terminalStage(phase, "")
	}
	if j.automatic {
		return j.checkAuto()
	}
	j.stages = append(j.stages, object{"phase": phase, "at_ms": time.Now().UnixMilli()})
	if len(j.stages) > 16 {
		j.stages = j.stages[len(j.stages)-16:]
	}
	total, done := 0, 0
	if j.boardControl != nil {
		total = 1
		if phase == "board-control-finished" || phase == "board-usb-identity-verified" {
			done = 1
		}
	}
	if j.kind == "identify" {
		total = 1
		if phase == "probe-finished" {
			done = 1
		}
	}
	return j.progress(object{"phase": phase, "done": done, "total": total, "stages": j.stages})
}
func (j *job) progress(progress object) error {
	var q stationtask.Transition
	q.Event = "update"
	j.configure(&q)
	q.Progress, _ = json.Marshal(progress)
	ok, e := j.s.registry.Change(j.ctx, q)
	if e != nil {
		return e
	}
	if !ok {
		return problem(409, "task activity interrupted")
	}
	return nil
}

func (r request) operationInput() object {
	doc := taskDocument(r.data)
	if r.member != nil {
		doc["collaborator_id"] = r.member["id"]
	}
	if r.share != "" {
		doc["share_creator"] = r.share
	}
	return doc
}
