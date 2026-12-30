import {active as running, createClient, taskError, taskRequestId} from '../tasks/client';
import type {Hardware} from '../board-control/model';
import type {DeviceReply} from '../device-directory/model';
import type {SerialIdentify} from '../device-directory/serial-identify';
import {controllerId, number, savedLocal, localDraft, canIdentifyLocal, controlSlot, canSaveLocal, confirmingHandoff, groupSlots, wiringMode,
  initialAllowAgent, portConnections, wiringLabel, fixedPort, replacementGroup, replacementConfirmed,
  localSlotKey, type Binding, type Slot, type Inventory, type Scan, type ScanSource, type WiringState, type WiringActions,
  type SlotDiagnosis, type WiringDiagnosis, type Pairing, type WiringGuide} from './model';
import {requestWiring, timedWiring} from './client';
import {RackStorage, type RackPreferences} from './rack-storage';
import {continueSetupHTTPS, probeSetupHTTPS, verifySetupHTTPS, managedOrigins, isDomainOrigin} from './setup-https';
import {createBatchPanel, type BatchReceipt} from './batch';
import {WiringDialog} from './view';
import {firstDiagramBay, initialRackPlan} from './station-layout';
import type {WatchRack} from './station-status';
import {canOpenPort, type FirstBoards} from './first-board';


/* A draft belongs to a single scan and controller origin. */
export function createControlSlots(browser: Window, onSaved: () => void, serialIdentify?: SerialIdentify,
  watchRack?: WatchRack, firstBoards?: FirstBoards) {
  interface PendingDevice {key: string; connection_id: string; managed?: boolean}
  interface TaskRecord {
    id: string;
    kind?: string;
    request_id?: string;
    targets?: {connection_id?: string; serial?: string}[];
    state?: string;
    created?: number;
    updated?: number;
    error?: string;
    result?: {diagnosis?: WiringDiagnosis; serial?: string; paired?: Pairing; code?: string; message?: string;
      control?: {controller?: string; slot?: number; provider?: string};
      operation?: string; controller?: string; slots?: BatchReceipt[]; slot_binding?: {state?: string}};
    flash?: {
      request_id?: string;
      attempt_id?: string;
      slot_control?: {slot_number?: number; slot_digest?: string; controller?: string; provider?: string;
        prior_serial?: string; any_uart?: boolean; verify?: boolean};
      identify_batch?: {controller?: string; slots?: {slot: number; slot_digest?: string; prior_serial?: string}[]};
    };
  }
  interface Task extends TaskRecord {
    state: string;
    outcome?: string;
    progress?: {phase?: string};
  }
  const global = browser, secureTryLimit = 19;
  const {h, render} = global.preact;
  const tr = (text: string) => global.DeckLabI18n?.translate(text) ?? text;
  const api = <T>(data: object) => requestWiring<T>(global.DeckLabUI.fetch.bind(global.DeckLabUI), data);
  let degraded = false;
  let refresh: (() => void) | undefined;
  let active: {dialog: HTMLDialogElement; dispose: () => void} | null = null;
  let pendingRack: Promise<void> | undefined;
  const warnPendingRack = (event: BeforeUnloadEvent) => {
    event.preventDefault();
    event.returnValue = true;
  };

  function errorText(error: unknown): string {
    return error instanceof Error ? error.message : String(error);
  }

  async function open(source?: string | Binding | {controlOnly:true} | null, unrecognized?: PendingDevice | null,
    openTaskDetails?: ((id: string) => void) | null, targetPort?: string, guideStep?: 'access' | 'wiring' | 'status', firstSetup = false) {
    if (active?.dialog.open) return;
    // close() clears open immediately, but the close event may follow a new click.
    active?.dispose();
    const serial = typeof source === 'string' ? source : '';
    const hint = source && typeof source === 'object' && 'key' in source ? source : null;
    const controlOnly = !!source && typeof source === 'object' && 'controlOnly' in source && source.controlOnly === true;
    const guided = !!guideStep;
    const dialog = document.createElement('dialog');
    active = {dialog, dispose};
    dialog.className = guided ? 'wiring-dialog wiring-onboarding' : controlOnly ? 'wiring-dialog wiring-quick-slot' : 'wiring-dialog';
    dialog.setAttribute('aria-labelledby', 'wiring-title');
    document.body.appendChild(dialog);
    const fixed = unrecognized?.managed ? unrecognized : null;
    let title = controlOnly ? '按槽位复位或进入下载模式' :
      guided ? '工位初始化向导' : serial ? '绑定控制槽位 · ' + serial : '工位接线';
    const state: WiringState = {get degraded() { return degraded; }, inventory:null, serial:serial || '', origin:'', token:'', scanId:'',
      groups:null, changes:new Map(), controller:'', controllers:[], query:'', handoff:null, busy:false, status:'',
      local:localDraft(null, serial || ''), controlOnly, networkOpen:!controlOnly, stationOverview:!controlOnly && !serial && !unrecognized,
      diagnoses:new Map(), pairings:new Map()};
    if (guideStep) state.guide = {...initialRackPlan(), watchRack, showRackStatus:guideStep === 'status',
      first:firstBoards ? {state:'loading'} : undefined,
      firstSetup, step:guideStep === 'access' ? 'access' : 'overview',
      accessStatus:'正在查询中心登记和 HTTPS…', httpsOrigin:'', pendingKey:''};
    if (fixed) unrecognized = null;
    let sequence = 0, revisionRequest = 0, historyRequest = 0;
    let accessTimer = 0, checkingAccess = false, accessGeneration = 0;
    const present = () => active?.dialog === dialog && dialog.open;
    const writable = (inventory: Inventory | null): inventory is Inventory =>
      present() && !degraded && !!inventory && inventory === state.inventory;
    const batch = createBatchPanel(global, () => draw(), present, async stale => {
      if (stale) {
        batch.clearSelection();
        clearScan();
      }
      /* A batch or repair save moves the wiring revision. Reload it so this
         dialog can scan or start again without being reopened. */
      try {
        const previous = state.inventory, request = ++revisionRequest;
        const inventory = await api<Inventory>({action:'list'});
        if (request !== revisionRequest || previous !== state.inventory || !previous || inventory.revision === previous.revision) return;
        onSaved();
        if (!present()) return;
        state.inventory = inventory;
        state.controllers = inventory.controllers.filter(item => item.origin === state.origin);
        clearScan();
        draw();
      } catch (_) {
        // Best effort: the next scan reports a stale revision with 409.
      }
    });
    const allRows = () => state.groups?.flatMap(group => group.rows) || [];
    const terminal = (status?: string) => ['cancelled', 'interrupted', 'failed', 'completed'].includes(status || '');
    let endedBatchIds: string[] = [];

    function showControlError(error: unknown, taskId?: string) {
      const blocker = (error as {blockingTask?: string} | null)?.blockingTask;
      state.status = errorText(error);
      if (!blocker || !/^[a-f0-9]{24}$/.test(blocker)) return taskId;
      if (!state.status.includes(blocker)) state.status += '（阻塞任务：' + blocker + '）';
      return blocker;
    }

    function singleReceipt(task: TaskRecord) {
      const result = task.result;
      // The owner validates the exact suffix before archiving it. Never
      // interpret arbitrary IDs in the error or a batch-wide error as links.
      const blocker = task.error?.match(/（阻塞任务：([a-f0-9]{24})）$/);
      return {diagnosis:result?.diagnosis, code:result?.code, serial:result?.serial,
        status:result?.slot_binding?.state === 'saved' ? 'bound' : task.state,
        message:blocker ? task.error?.slice(0, blocker.index) : task.error || result?.message,
        blocking_task_id:blocker?.[1]};
    }

    function rememberDiagnosis(key: string, task: TaskRecord, row?: Slot, receipt: BatchReceipt = singleReceipt(task)) {
      if (!key) return;
      const {diagnosis, code, status, message, blocking_task_id, serial, uart_connection_id, usb} = receipt;
      const record: SlotDiagnosis = {taskId:task.id, taskState:task.state, updated:task.updated || task.created,
        serial, uart_connection_id, usb,
        origin:state.origin, rowSerial:row?.serial, rowDigest:row?.slot_digest,
        connectionId:unrecognized?.connection_id, diagnosis, code, status, message, blocking_task_id};
      state.diagnoses?.set(key, record);
    }

    async function storedTasks(query: string): Promise<TaskRecord[] | null> {
      try {
        const response = await global.DeckLabUI.fetch('/api/tasks?' + query, {cache:'no-store'});
        if (!response.ok) return null;
        const data = await response.json();
        return Array.isArray(data?.tasks) && data.tasks.every((task: TaskRecord) => typeof task?.id === 'string')
          ? data.tasks : null;
      } catch (_) {
        return null;
      }
    }

    // The collector hashes the origin and full slot key. Never substitute a
    // display name for an unverifiable digest when loading history.
    function matchesSlot(row: Slot, controller: string | undefined, digests: (string | undefined)[]) {
      const supplied = digests.filter(value => value !== undefined);
      if (supplied.length) return !!row.slot_digest && supplied.every(value => value === row.slot_digest);
      const id = controllerId(row);
      if (!controller || (controller !== id && controller !== row.name)) return false;
      // Older archives have no digest. Only use an unambiguous legacy match.
      return ![...state.controllers, ...(state.inventory?.controllers || [])].some(item =>
        (item.id === id || item.id === controller || item.name === controller)
          && (item.id !== id || item.origin !== state.origin));
    }

    function singleSlotMatches(task: TaskRecord, row: Slot, live?: {digest?: string}) {
      const control = task.flash?.slot_control, pairing = task.result?.paired;
      if (task.flash?.identify_batch || task.result?.operation === 'identify-batch' || control?.provider) return false;
      if (control ? control.slot_number !== Number(number(row)) : !live) return false;
      if (pairing && (pairing.connection_id !== unrecognized?.connection_id || !pairing.connection_id)) return false;
      if (!live) return matchesSlot(row, control?.controller, [control?.slot_digest, pairing?.slot_digest]);
      // Pin the first accepted digest for this task only. A later poll or
      // pairing record may confirm it, but must never replace it.
      live.digest ??= control?.slot_digest;
      return [control?.slot_digest, pairing?.slot_digest].every(value => value === undefined || value === live.digest);
    }

    function rowReceipt(task: TaskRecord, row: Slot): BatchReceipt | undefined {
      if (task.kind !== 'hardware-enter-download' || task.flash?.slot_control?.provider) return;
      const batch = task.flash?.identify_batch;
      if (batch) {
        // slot_control describes only the last slot visited. Match the plan
        // entry for this receipt, never the digest of a different slot.
        if (batch.controller !== controllerId(row) || !Array.isArray(task.result?.slots)
            || (task.result.controller && task.result.controller !== batch.controller)) return;
        const slot = Number(number(row));
        if (batch.slots !== undefined && !Array.isArray(batch.slots)) return;
        const plan = batch.slots?.find(item => item?.slot === slot);
        if (batch.slots && !plan) return;
        const control = task.flash?.slot_control;
        const current = control?.slot_number === slot ? control : undefined;
        if (!plan?.slot_digest && !current && control?.slot_digest) return;
        if (!matchesSlot(row, batch.controller, [plan?.slot_digest, current?.slot_digest])) return;
        const receipt = task.result.slots.find(item => item?.slot === slot);
        if (!receipt || (receipt.controller && receipt.controller !== batch.controller)) return;
        if (receipt.serial && receipt.identity?.serial && receipt.serial !== receipt.identity.serial) return;
        const serial = receipt.serial || receipt.identity?.serial || receipt.prior_serial || plan?.prior_serial
          || (current?.controller === batch.controller ? current.prior_serial : '');
        if (row.serial && serial !== row.serial) return;
        return receipt;
      }
      if (!singleSlotMatches(task, row)) return;
      if (task.result?.paired && !task.result.serial) {
        if (row.serial || state.serial || task.state !== 'completed') return;
      } else if (row.serial && (task.result?.serial || task.flash?.slot_control?.prior_serial) !== row.serial) return;
      return singleReceipt(task);
    }

    // watchResult pins the task ID from this POST (or its request-ID lookup).
    // v1.19.184 reports the digest in slot_control but not in the scan. Only
    // this live operation can supply the missing association, never history.
    function liveSlotObserver(key: string, row: Slot | undefined, requestId: string) {
      const pending = unrecognized, scan = state.scanId;
      const live = {digest:row?.slot_digest};
      function matchesRequest(task: Task, slot: Slot) {
        if (!scan || state.scanId !== scan || !allRows().includes(slot) || state.controller !== controllerId(slot)
            || pending !== unrecognized || (task.kind && task.kind !== 'hardware-enter-download')) return false;
        const ids = [task.request_id, task.flash?.request_id, task.flash?.attempt_id];
        if (ids.some(id => id != null && id !== requestId)) return false;
        if (pending && task.targets && (task.targets.length !== 1
            || task.targets[0]?.connection_id !== pending.connection_id)) return false;
        const control = task.flash?.slot_control, result = task.result?.control;
        const controller = (name?: string) => name === slot.name || name === controllerId(slot);
        if (control) {
          if (!controller(control.controller) || (pending && (control.any_uart || control.verify))) return false;
          if (control.prior_serial != null && control.prior_serial !== slot.serial) return false;
        }
        if (result) {
          if (result.provider && result.provider !== 'home-assistant') return false;
          if (result.controller && !controller(result.controller)) return false;
          if (result.slot != null && result.slot !== Number(number(slot))) return false;
        }
        return singleSlotMatches(task, slot, live);
      }
      return (task: Task) => {
        if (row && !matchesRequest(task, row)) throw new Error('任务响应与请求不匹配');
        if (task.state === 'running' || task.state === 'queued') return;
        rememberDiagnosis(key, task, row);
        if (!task.result?.paired) state.pairings?.delete(key);
      };
    }

    function reconcileBatch(rows: Slot[], recent?: TaskRecord[] | null) {
      if (!recent?.length) return;
      // A newer task can win the same slot's history row. Keep one page of
      // confirmed IDs to reject stale running snapshots, never as receipts.
      const finished = recent.filter(item => item.id && terminal(item.state) && item.result?.operation === 'identify-batch'
        && rows.some(row => rowReceipt(item, row)));
      endedBatchIds = [...new Set([...finished.map(item => item.id), ...endedBatchIds])].slice(0, 20);

      // Only a complete, matching batch may settle an existing watch.
      const {task, plan} = batch.state;
      if (!task?.id || !running(task) || !plan || plan.origin !== state.origin) return;
      const final = finished.find(item => item.id === task.id && item.flash?.identify_batch?.controller === plan.controller);
      const slots = final?.result?.slots;
      if (!final || !Array.isArray(slots) || !slots.length) return;
      for (const slot of slots) {
        const planned = plan.slots.find(p => p.slot === slot?.slot);
        const row = rows.find(r => r.key === planned?.key);
        if (!row || rowReceipt(final, row) !== slot) return;
      }
      for (const old of task.result?.slots || []) {
        const slot = slots.find(item => item.slot === old.slot);
        const serial = slot?.serial || slot?.identity?.serial;
        if (!slot || (old.serial && serial && serial !== old.serial)) return;
      }
      batch.settle(final);
    }

    function loadSlotDiagnoses(rows: Slot[]) {
      const generation = sequence, request = ++historyRequest;
      const connectionId = unrecognized?.connection_id;
      const localController = state.local.controller;
      const current = () => present() && generation === sequence && request === historyRequest
        && connectionId === unrecognized?.connection_id;
      for (const row of rows) {
        const previous = state.diagnoses?.get(row.key);
        if (previous && (previous.origin !== state.origin || previous.rowSerial !== row.serial
            || previous.rowDigest !== row.slot_digest || previous.connectionId !== connectionId)) {
          state.diagnoses?.delete(row.key);
          state.pairings?.delete(row.key);
        }
      }
      // Both queries belong to this scan. Render either reply immediately,
      // then compare their candidates by task time, independent of arrival.
      const previous = new Map(state.diagnoses);
      let recent: TaskRecord[] | null | undefined = rows.length ? undefined : [];
      let pairs: TaskRecord[] | null | undefined = connectionId ? undefined : [];
      const timestamp = (task: TaskRecord) => task.updated || task.created || 0;
      function update() {
        if (!current()) return;
        state.diagnosisUnavailable = recent === null || pairs === null;
        reconcileBatch(rows, recent);
        const candidates = [...(recent || []), ...(pairs || [])].sort((a, b) => timestamp(b) - timestamp(a));
        for (const row of rows) {
          // A live result written since either request started wins even if
          // the collector did not include a timestamp.
          const prior = previous.get(row.key);
          if (prior !== state.diagnoses?.get(row.key)) continue;
          let match: TaskRecord | undefined, receipt: BatchReceipt | undefined;
          for (const task of candidates) {
            receipt = rowReceipt(task, row);
            if (receipt) { match = task; break; }
          }
          if (match && running(match) && (endedBatchIds.includes(match.id)
              || (prior?.taskId === match.id && terminal(prior.taskState)))) continue;
          if (!recent || !pairs) {
            if (!match || (prior && (prior.updated || 0) >= timestamp(match))) continue;
          }
          state.pairings?.delete(row.key);
          if (match) {
            rememberDiagnosis(row.key, match, row, receipt);
            if (match.result?.paired) state.pairings?.set(row.key, match.result.paired);
          } else state.diagnoses?.delete(row.key);
          const rendered = state.diagnoses?.get(row.key);
          if (rendered) previous.set(row.key, rendered);
          else previous.delete(row.key);
        }
        draw();
      }
      if (rows.length) void storedTasks('limit=20').then(tasks => {
        recent = tasks;
        update();
      });
      if (connectionId) void storedTasks('connection_id=' + encodeURIComponent(connectionId) + '&limit=10').then(tasks => {
        if (!current()) return;
        pairs = tasks?.filter(task => task.kind === 'hardware-enter-download' && task.state === 'completed'
          && task.result?.paired?.connection_id === connectionId && task.result.serial === '') || null;
        const local = pairs?.find(task => task.flash?.slot_control?.provider === 'esphome-board'
          && (!task.result?.paired?.slot_digest || task.result.paired.slot_digest === task.flash.slot_control.slot_digest));
        const control = local?.flash?.slot_control;
        if (localController && localController === state.local.controller && control && !state.serial && !state.busy) {
          const key = localSlotKey(localController, control.slot_number ?? null);
          if (previous.get(key) === state.diagnoses?.get(key)) {
            state.localPairing = {...local?.result?.paired, slot:control.slot_number, provider:control.provider,
              controller:localController};
          }
        }
        update();
      });
    }

    /* Older stations have no login handoff. Only test browser reachability
       there, keeping their existing HTTPS sign-in flow. */
    async function reaches(origin: string) {
      let timer = 0;
      try {
        await Promise.race([
          global.fetch(origin + '/healthz', {mode:'no-cors', cache:'no-store', credentials:'omit', referrerPolicy:'no-referrer'}),
          new Promise((_, reject) => { timer = global.setTimeout(() => reject(new Error('timeout')), 5000); }),
        ]);
        return true;
      } catch (_) {
        return false;
      } finally {
        global.clearTimeout(timer);
      }
    }

    /* Leave only from the access step with nothing in progress to lose. */
    function canLeave(origin: string) {
      const guide = state.guide;
      return !!guide && !!(guide.firstSetup || guide.httpsHandoff) && !!origin && global.location.protocol === 'http:' && guide.step === 'access'
        && origin !== guide.retiredOrigin && guide.renameDraft === undefined && !guide.renaming
        && !state.busy && !state.changes.size && !guide.pendingKey && !guide.verified;
    }

    async function refreshAccess() {
      const guide = state.guide;
      if (!guide || !present() || checkingAccess || guide.enrolling || guide.renaming || guide.leaving || guide.reopenStation) return;
      global.clearTimeout(accessTimer);
      checkingAccess = true;
      const generation = accessGeneration;
      try {
        const fetch = global.DeckLabUI.fetch.bind(global.DeckLabUI);
        const [access, enrollment] = await Promise.all([fetch('/api/access'), fetch('/api/fleet-node')]);
        const [info, fleet] = await Promise.all([access.ok ? access.json() : null, enrollment.ok ? enrollment.json() : null]);
        if (!present() || generation !== accessGeneration) return;
        guide.httpsLocalOnly = info?.https_local_only === true;
        guide.firewallPort = info?.windows_firewall?.port;
        const handoff = Array.isArray(info?.setup_https_origins);
        guide.httpsHandoff = handoff;
        const managed = managedOrigins(info?.managed_https_origins);
        guide.previousIP = managed.includes(global.location.origin) && isDomainOrigin(global.location.origin)
          ? managed.find(origin => !isDomainOrigin(origin)) : undefined;
        const standalone = !managed.length && info?.https_center_managed === false && !!fleet
          && (fleet.enrolled || fleet.self_enrollment === false);
        let origins = guide.httpsLocalOnly ? [] : managed;
        if (handoff && (standalone || !guide.httpsLocalOnly)) {
          origins = managedOrigins(info.setup_https_origins).filter(origin => standalone || managed.includes(origin));
        } else if (standalone && global.location.protocol === 'https:' && info?.admin_browser_session) {
          origins = [global.location.origin];
        }
        guide.httpsStandalone = standalone && !!origins.length;
        guide.httpsUnavailable = info?.setup_https_state === 'failed' || info?.setup_https_state === 'disabled'
          ? info.setup_https_state : undefined;
        const address = origins.find(isDomainOrigin) || origins.find(origin => origin === info?.public_origin) || origins[0] || '';
        guide.accessFailed = !access.ok || !enrollment.ok;
        if (fleet) {
          guide.accessChecked = true;
          guide.selfEnrollment = fleet.self_enrollment === true;
          guide.enrolled = fleet.enrolled === true;
          guide.stationName ??= typeof fleet.name === 'string' ? fleet.name : '';
          guide.registeredName = guide.enrolled && typeof fleet.name === 'string' ? fleet.name : '';
          guide.selfEnrolled = guide.enrolled && fleet.self_enrolled === true;
          guide.fleetRevision = typeof fleet.revision === 'number' ? fleet.revision : undefined;
        }
        if (guide.httpsOrigin !== address) { guide.secureTries = 0; guide.httpsReady = false; }
        guide.httpsOrigin = address;
        guide.httpsBindPending = !address && info?.https_pending_listeners > 0;
        guide.secure = origins.includes(global.location.origin);
        const certificateState: Record<string, string> = {
          'address-not-assigned': '中心暂未授权签发当前 IP。请核对工位网络或联系中心管理员。',
          'registration-refused': '中心已拒绝此工位的证书申请。请联系中心管理员。',
          'registration-changed': '中心的工位登记已变更。请联系中心管理员。',
          'issuer-unavailable': '中心的证书签发暂不可用，可以先开始接线。',
          'retrying': '证书申请暂未完成，DeckLab 会自动重试。可以先开始接线。',
        };
        const certificateNotice = certificateState[fleet?.certificate_status];
        guide.certificateAttention = !!certificateNotice;
        const registrationError = guide.enrollmentError || fleet?.error;
        if (guide.httpsBindPending) guide.accessStatus = 'HTTPS 监听地址或端口暂不可用，工位会自动重试。若 IP 已更换，请核对系统配置和中心分配的地址。';
        else if (guide.httpsUnavailable === 'failed') guide.accessStatus = 'HTTPS 启动失败。请在系统配置中检查监听地址、端口和证书。可以先在本机接线。';
        else if (guide.httpsUnavailable === 'disabled') guide.accessStatus = 'HTTPS 已关闭。可在系统配置中启用，也可以先在本机接线。';
        else if (address) guide.accessStatus = guide.httpsStandalone ? '工位 HTTPS 已启动。' : '中心签发的证书已加载。';
        else if (registrationError) guide.accessStatus = registrationError;
        else if (guide.accessFailed) guide.accessStatus = '暂时无法读取登记状态，仍可在本机继续接线。';
        else if (guide.enrolled && guide.httpsLocalOnly) guide.accessStatus = certificateNotice || '';
        else if (guide.enrolled) guide.accessStatus = certificateNotice || '工位已登记，正在申请 HTTPS 证书。';
        else if (guide.selfEnrollment) guide.accessStatus = '填写工位名称后，DeckLab 会用当前 IP 自动登记。';
        else guide.accessStatus = '可在系统配置的资源共享页登记中心。';
        if (canLeave(address) && !guide.httpsReady) {
          const unreachable = handoff
            ? '暂时无法确认工位 HTTPS。请检查域名、网络、防火墙和浏览器对根证书的信任设置。可以先在本机接线。'
            : '证书已签发，但这个浏览器暂时打不开工位 HTTPS。请检查网络，并确认浏览器已信任组织的根证书。可以先在本机接线。';
          // Keep waiting for DNS on current stations. An IP handoff would
          // consume the first switch without offering a domain login.
          const waiting = handoff ? '正在等待工位域名生效，可以先在本机继续使用。' : '证书已签发，正在等待工位域名生效。约一分钟后仍无法连接时，会尝试证书中的 IP 地址。';
          const waitForName = isDomainOrigin(address) && (handoff || origins.length > 1 && (guide.secureTries ?? 0) < secureTryLimit - 1);
          guide.accessStatus = guide.secureTries ? (waitForName ? waiting : unreachable)
            : handoff ? '正在确认 HTTPS 地址和本机是同一个工位…' : '证书已签发，正在确认这个浏览器能打开工位 HTTPS…';
          draw();
          // Verify a newly resolved name without issuing a login ticket.
          const candidates = waitForName ? [address] : [address, ...origins.filter(origin => origin !== address)];
          let target = '';
          for (const origin of candidates) {
            const current = () => present() && generation === accessGeneration && canLeave(origin);
            if (!current()) continue;
            if (handoff) {
              const proof = await probeSetupHTTPS(global, origin);
              if (!proof || !current() || info.setup_https_check && !await verifySetupHTTPS(global, proof)) continue;
            } else if (!await reaches(origin)) continue;
            target = origin;
            break;
          }
          if (!present() || generation !== accessGeneration) return;
          if (!canLeave(target || address)) guide.accessStatus = guide.httpsStandalone ? '工位 HTTPS 已启动。' : '中心签发的证书已加载。';
          else if (target) {
            guide.httpsReady = true;
            guide.secureTries = 0;
            guide.httpsOrigin = target;
            guide.accessStatus = handoff ? 'HTTPS 已就绪。可切换到工位地址，保留本次登录。' : '工位 HTTPS 已启动。';
          } else {
            guide.secureTries = (guide.secureTries ?? 0) + 1;
            guide.accessStatus = waitForName && guide.secureTries < secureTryLimit ? waiting : unreachable;
          }
        }
      } catch (_) {
        if (generation === accessGeneration) {
          guide.accessFailed = true;
          guide.accessStatus = guide.enrollmentError || '暂时无法读取登记状态，仍可在本机继续接线。';
        }
      } finally {
        checkingAccess = false;
        if (present() && !guide.enrolling && !guide.renaming && !guide.reopenStation) {
          draw();
          const retrySecure = !!guide.secureTries && (guide.httpsHandoff || guide.secureTries < secureTryLimit) && canLeave(guide.httpsOrigin);
          const waitingForCertificate = !guide.httpsOrigin && !guide.httpsUnavailable &&
            (!guide.accessChecked || guide.enrolled && !guide.httpsLocalOnly);
          if (!guide.leaving && (waitingForCertificate || guide.httpsBindPending || guide.accessFailed || retrySecure
              || Date.now() < (guide.refreshUntil ?? 0))) {
            accessTimer = global.setTimeout(refreshAccess, generation !== accessGeneration ? 0 : (guide.secureTries ?? 0) >= secureTryLimit ? 20000 : 4000);
          }
        }
      }
    }

    function finishAccess() {
      if (!state.guide?.firstSetup) return;
      state.guide.firstSetup = false;
      if (!global.location.search) return;
      const entryURL = new URL(global.location.href);
      if (entryURL.searchParams.get('setup') !== 'workstation') return;
      entryURL.searchParams.delete('setup');
      global.history.replaceState(global.history.state, '', entryURL);
    }

    function showGuideStep(step: WiringGuide['step']) {
      const guide = state.guide;
      if (!guide || state.busy || guide.leaving) return;
      if (step === 'access') void refreshAccess();
      if (guide.step === step) return;
      if (step === 'connect') guide.photo ??= 'place';
      guide.step = step;
      // Never redirect in the middle of wiring, even if a certificate arrives late.
      if (step !== 'access') finishAccess();
      watchFirstStep();
      draw();
      focusGuide();
      if (step === 'identify') refreshIdleGuide();
    }

    function focusGuide() {
      const body = dialog.querySelector?.('.wiring-body');
      if (body) body.scrollTop = 0;
      dialog.querySelector?.<HTMLElement>('#wiring-guide-step-title')?.focus({preventScroll:true});
    }

    // Both wiring a new port and identifying an existing one can change
    // inventory. Never discard a selection, scan or receipt on a passive read.
    function refreshIdleGuide() {
      const guide = state.guide;
      if (!present() || guide?.step !== 'identify' || !state.inventory || state.busy || state.scanId ||
          state.changes.size || guide.pendingKey || guide.verified || guide.paired || state.local.serial ||
          state.local.slot !== null || state.details || state.verifiedSlot) return;
      void refreshGuide(state.status);
    }

    async function refreshGuide(status: string) {
      if (state.busy || state.changes.size || state.guide?.verified) return;
      state.busy = true;
      draw();
      try { await nextBoard(status); }
      catch (error) { state.status = errorText(error); }
      finally { state.busy = false; if (present()) draw(); }
    }

    /* The console-only view hides the slot editors that saved wiring opens. */
    function showEditors() {
      if (state.guide && wiringMode(state) === 'serial') state.guide.wiringMode = 'reset';
    }

    async function nextBoard(status: string) {
      const guide = state.guide;
      if (!guide || !present()) return;
      const selected = state.local.controller;
      clearScan();
      state.status = status;
      unrecognized = null;
      targetPort = undefined;
      guide.pendingKey = '';
      // Keep the user's illustrated pinout on refresh. It never selects a real slot.
      guide.verified = undefined;
      guide.paired = undefined;
      state.localPairing = undefined;
      state.serial = '';
      const generation = sequence;
      const inventory = await api<Inventory>({action:'list'});
      if (!present() || generation !== sequence) return;
      state.inventory = inventory;
      state.controllers = inventory.controllers.filter(item => item.origin === state.origin);
      const controller = inventory.serial_controllers?.find(item => item.key === selected);
      state.local = localDraft(inventory, '');
      if (controller) state.local = {...state.local, controller:controller.key, controllerNumber:controller.number?.toString() || ''};
    }

    function clearScan() {
      sequence++;
      state.verifiedSlot = undefined;
      state.diagnosisUnavailable = false;
      state.scanId = '';
      state.groups = null;
      state.handoff = null;
      state.query = '';
      state.changes.clear();
      state.details = undefined;
    }

    function updateDraft() {
      state.verifiedSlot = undefined;
      const count = state.changes.size;
      state.status = count && !confirmingHandoff(state) ? '待保存 ' + count + ' 个槽位' : '';
      state.details = undefined;
    }

    function pending(row: Slot, selected: string, allowed: boolean) {
      if (selected === row.serial && allowed === row.allow_agent && !row.legacy && !row.suspended) state.changes.delete(row.key);
      else state.changes.set(row.key, {serial:selected, allow_agent:allowed});
    }

    function bind(row: Slot) {
      for (const other of allRows()) {
        if (other.key === row.key) continue;
        if (other.serial === state.serial) pending(other, '', false);
        else if (state.changes.get(other.key)?.serial === state.serial) state.changes.delete(other.key);
      }
      pending(row, state.serial, initialAllowAgent(state.serial, row));
    }

    async function scan(action: ScanSource) {
      if (!present() || state.busy || !state.inventory) return false;
      clearScan();
      const generation = sequence;
      state.status = '正在读取接线…';
      draw();
      try {
        const result = await api<Scan>({action, revision:state.inventory.revision, origin:state.origin.trim(),
          token:state.token, controller:state.controller});
        if (!present() || generation !== sequence) return false;
        state.origin = result.origin;
        const controllers = new Map(state.controllers.map(item => [item.id, item]));
        // A scoped response can contain just the selected controller.
        for (const item of result.controllers) controllers.set(item.id, item);
        state.controllers = [...controllers.values()].sort((left, right) =>
          (left.area + left.name).localeCompare(right.area + right.name));
        if (result.boards) state.inventory.boards = result.boards;
        state.groups = groupSlots(result.slots);
        state.scanId = result.scan;
        loadSlotDiagnoses(result.slots);
        const handoff = state.inventory.handoff;
        state.handoff = state.serial && handoff?.origin === state.origin
          ? result.slots.find(row => row.key === handoff.key && row.present && row.suspended) || null : null;
        if (state.handoff) bind(state.handoff);
        updateDraft();
        return true;
      } catch (error) {
        if (present() && generation === sequence) state.status = errorText(error);
        return false;
      } finally {
        if (present() && generation === sequence) draw();
      }
    }

    async function controlLocal(command: 'reset' | 'enter-download') {
      const {inventory, local:draft} = state;
      if (!writable(inventory) || state.busy || batch.state.busy || state.changes.size || state.resetReceipt?.unknown) return;
      const target = controlSlot(inventory, draft);
      if (!target?.ready) return;
      const {controller, slot, serial} = target;
      const port = fixedPort(serial) ? inventory.managed_ports?.find(item => item.port_ref === serial) : undefined;
      if (fixedPort(serial) && !port?.connection_id) return;
      const label = [controller.label || controller.key, controller.port].filter(Boolean).join(' · ') + ' · ' + tr('槽位 ') + slot
        + ' · ' + (serial ? wiringLabel(inventory, serial) : tr('未绑定'));
      const title = command === 'reset' ? '确认按槽位复位？' : '确认按槽位进入下载模式？';
      if (!global.confirm(tr(title) + '\n' + label + '\n' +
          tr('请核对实际接线。该槽位的板卡会重启，不会写盘或修改绑定。'))) return;
      if (!writable(inventory) || state.local !== draft || state.busy || batch.state.busy || state.changes.size) return;
      const requestId = taskRequestId();
      const receipt: NonNullable<WiringState['resetReceipt']> = {serial:label, requestId, status:'正在等待控制器应答…'};
      state.resetReceipt = receipt;
      state.status = '';
      state.details = state.verifiedSlot = undefined;
      state.busy = true;
      const current = () => present() && state.resetReceipt === receipt;
      const client = createClient(global.DeckLabUI.fetch.bind(global.DeckLabUI));
      draw();
      try {
        let started: {task: Task};
        try {
          started = await api({action:'control-serial-slot', command, controller_key:controller.key,
            controller_connection_id:controller.connection_id, revision:inventory.revision, slot,
            ...(port ? {port_connections:{[serial]:port.connection_id}} : {}),
            expected_serial:serial, request_id:requestId});
          if (!started?.task?.id || started.task.request_id !== requestId) throw new Error(tr('任务响应与请求不匹配'));
        } catch (error) {
          const code = (error as {status?: number} | null)?.status;
          if (code && code < 500) {
            receipt.status = errorText(error);
            state.details = showControlError(error);
            state.status = '';
            return;
          }
          started = await client.request<{task: Task}>('/api/task?request_id=' + encodeURIComponent(requestId));
        }
        const reply = await client.watchResult<Task, {action?:string; control_result?:string;
          control?:{provider?:string; slot?:number; acknowledged?:boolean; transport?:string; observation?:string}}>(
          started.task, {key:''}, task => {
            const assigned = port ? '' : serial;
            const connection = port?.connection_id || controller.connection_id;
            if (task.request_id !== requestId || task.kind !== 'hardware-' + command || task.targets?.length !== 1
                || !task.targets[0] || (task.targets[0].serial || '') !== assigned
                || !assigned && (!connection || task.targets[0].connection_id !== connection)
                || task.state === 'completed' && task.outcome !== 'acknowledged') {
              throw new Error(tr('任务响应与请求不匹配'));
            }
            receipt.taskId = task.id;
            draw();
          }, current);
        if (!current()) return;
        if (reply?.action !== command || reply.control_result !== 'acknowledged' || reply.control?.provider !== 'esphome-board'
            || reply.control.slot !== slot || reply.control.transport !== 'serial' || reply.control.acknowledged !== true
            || reply.control.observation !== 'not-checked') {
          throw new Error(tr('任务响应与请求不匹配'));
        }
        receipt.status = command === 'reset' ? '控制器已确认复位，请从串口核对系统启动。'
          : '控制器已确认下载模式请求，请在刷机工作区核对 USB 目标。';
      } catch (error) {
        const task = taskError(error).task as Task | undefined;
        receipt.unknown = task?.outcome !== 'not-issued';
        receipt.status = errorText(error) + (receipt.unknown ? ' · ' + tr('请先核对原任务。请求编号 ') : '');
      } finally {
        state.busy = false;
        if (current()) draw();
      }
    }

    async function identify(row?: Slot) {
      const {inventory, local:draft} = state;
      if (!writable(inventory) || state.busy || !unrecognized || state.serial) return;
      let selection: object, confirmation: string, expected: string | undefined;
      if (row) {
        if (!allRows().includes(row) || !state.scanId || row.occupied_online || !row.entities['enter-download']) return;
        selection = {action:'identify-slot', scan:state.scanId, slot:row.key};
        confirmation = tr('确认让 ') + row.name + ' · ' + tr('槽位 ') + number(row) + tr(' 进入下载模式？板卡会复位。');
      } else {
        if (!canIdentifyLocal(inventory, draft) || state.resetReceipt?.unknown || state.changes.size) return;
        const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
        if (!controller) return;
        expected = controlSlot(inventory, draft)?.serial;
        selection = {action:'identify-serial-slot', controller_key:controller.key,
          controller_connection_id:controller.connection_id, slot:draft.slot, ...(expected ? {expected_serial:expected} : {})};
        confirmation = tr('确认让 ') + (controller.label || controller.key) + ' · ' + tr('槽位 ') + draft.slot
          + (expected ? ' · ' + expected : '')
          + tr(' 进入下载模式？板卡会复位。');
      }
      if (!global.confirm(confirmation + (targetPort ? '\n' + tr('目标板串口：') + targetPort : ''))) return;
      if (!writable(inventory) || state.busy || !row && state.local !== draft) return;
      state.verifiedSlot = undefined;
      const client = createClient(global.DeckLabUI.fetch.bind(global.DeckLabUI));
      const requestId = taskRequestId();
      if (expected !== undefined) state.resetReceipt = undefined;
      state.busy = true;
      state.details = undefined;
      state.status = '正在等待板卡进入下载模式并核对串口…';
      draw();
      const diagnosisKey = row ? row.key : localSlotKey(draft.controller, draft.slot);
      const observe = liveSlotObserver(diagnosisKey, row, requestId);
      const generation = sequence;
      let id: string | undefined;
      let rejected = false;
      try {
        let started: {task: Task};
        try {
          started = await api({...selection, revision:inventory.revision, request_id:requestId, ...unrecognized});
          if (expected && (!started?.task?.id || started.task.request_id !== requestId)) throw new Error(tr('任务响应与请求不匹配'));
        } catch (error) {
          const status = (error as {status?: number} | null)?.status;
          if (status && status < 500) {
            rejected = true;
            throw error;
          }
          started = await client.request<{task: Task}>('/api/task?request_id=' + encodeURIComponent(requestId))
            .catch(() => { throw new Error('控制回执未收到，请查看原任务和板卡状态。'); });
        }
        const result = await client.watchResult<Task, {serial?: string; flash_usb?: string; paired?: Pairing;
          diagnosis?: WiringDiagnosis; slot_binding?: {state?: string; message?: string}}>(started.task, {key:''}, task => {
          if (generation !== sequence || !present()) return;
          if (expected && (task.request_id !== requestId || task.kind !== 'hardware-enter-download'
              || task.targets?.length !== 1 || task.targets[0]?.connection_id !== unrecognized?.connection_id)) {
            throw new Error(tr('任务响应与请求不匹配'));
          }
          observe(task);
          id = task.id;
          if (task.progress?.phase === 'reading-board-serial') {
            state.status = 'USB 和串口已核对，正在读取板载序列号…';
            draw();
          } else if (task.progress?.phase === 'checking-usb-identity') {
            state.status = '控制器已确认，正在等待下载 USB 并核对原串口…';
            draw();
          } else if (task.progress?.phase === 'pairing-usb-uart') {
            state.status = 'USB 已出现，正在核对串口回显…';
            draw();
          }
        }, present);
        if (!writable(inventory) || generation !== sequence) return;
        if (expected && expected !== result?.serial) throw new Error(tr('返回的板号与原槽位不符，请核对接线。'));
        if (!result?.serial && result?.paired) {
          // Pair-only: the two cables reach one board, but no serial exists yet.
          if (diagnosisKey) state.pairings?.set(diagnosisKey, result.paired);
          if (!row && draft.controller) {
            state.localPairing = {...result.paired, slot:draft.slot ?? undefined, provider:'esphome-board',
              controller:draft.controller};
          }
          if (state.guide) state.guide.paired = result.paired;
          state.status = 'USB 和串口已配对，板号待定。串口登录识别后会补上板号。';
          return;
        }
        if (!result?.serial) throw new Error('未取得已核验的板卡序列号');
        // A full identification supersedes an earlier pair-only record.
        if (diagnosisKey) state.pairings?.delete(diagnosisKey);
        if (!row && state.localPairing?.slot === draft.slot) state.localPairing = undefined;
        if (state.guide) state.guide.paired = undefined;
        state.serial = result.serial;
        if (!inventory.boards.some(board => board.serial === state.serial)) {
          inventory.boards.push({serial:state.serial, uart:targetPort, flash_usb:result.flash_usb});
        }
        if (state.guide) state.guide.verified = {serial:state.serial, uart:targetPort, usb:result.flash_usb};
        if (row) {
          state.local = localDraft(inventory, state.serial);
          if (result.slot_binding?.state === 'saved') {
            // The collector already saved this slot. Nothing is left to save
            // here; reopen the wiring to see the new revision.
            onSaved();
            state.changes.clear();
            state.status = '已识别 ' + state.serial + '，槽位接线已自动保存。';
          } else {
            bind(row);
            state.status = result.slot_binding?.state === 'identity-bound-slot-unsaved'
              ? '已识别 ' + state.serial + '。' + (result.slot_binding.message || '身份已绑定、槽位未保存') + '，核对后点击保存接线。'
              : '已识别 ' + state.serial + '。核对槽位后点击保存接线。';
          }
        } else {
          state.local = {...draft, serial:state.serial,
            allowAgent:initialAllowAgent(state.serial, savedLocal(inventory, state.serial))};
          const bound = savedLocal(inventory, state.serial);
          if (bound && bound.controller_key === draft.controller && bound.slot === draft.slot) {
            const board = inventory.boards.find(item => item.serial === state.serial);
            if (board && targetPort) board.uart = targetPort;
            state.status = tr('原板已核实，保留原槽位接线和授权。') + ' ' + state.serial;
            onSaved();
          } else state.status = '已识别 ' + state.serial + '。核对槽位后点击保存串口接线。';
        }
      } catch (error) {
        if (present() && generation === sequence) {
          id = showControlError(error, id);
          // The probe itself resets the board. A missing reply must not
          // make a second physical button press look like a safe retry.
          const task = taskError(error).task as Task | undefined;
          if (expected !== undefined && !rejected && (!task || task.outcome === 'unknown' || task.state === 'interrupted')) {
            state.resetReceipt = {serial:expected || tr('槽位 ') + draft.slot, requestId,
              status:tr('请先核对原任务。请求编号 '), unknown:true};
          }
        }
      } finally {
        state.busy = false;
        if (present()) {
          if (generation === sequence) state.details = id;
          draw();
        }
      }
    }

    /* Reset a saved slot and check that its bound board answers, by its own
       console echo or its own USB serial. Nothing is bound or saved. */
    async function verify(row: Slot) {
      const {inventory} = state;
      if (!writable(inventory) || state.busy || unrecognized || state.serial || state.changes.size
        || !allRows().includes(row) || !state.scanId || !row.serial || !row.present || row.suspended || row.legacy
        || !row.entities['enter-download']) return;
      const confirmation = tr('确认让 ') + row.name + ' · ' + tr('槽位 ') + number(row)
        + tr(' 复位并核对已绑定的板卡？板卡会复位。') + '\n' + tr('已绑定板卡：') + row.serial
        + '\n' + tr('核对后板卡会停在下载模式（loader）。需要启动系统时，请点“复位回系统”。');
      if (!global.confirm(confirmation)) return;
      state.verifiedSlot = undefined;
      const client = createClient(global.DeckLabUI.fetch);
      const requestId = Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
        byte => byte.toString(16).padStart(2, '0')).join('');
      state.busy = true;
      state.details = undefined;
      state.status = '正在复位板卡并核对…';
      draw();
      const observe = liveSlotObserver(row.key, row, requestId);
      const generation = sequence;
      let id: string | undefined;
      try {
        let started: {task: Task};
        try {
          started = await api({action:'verify-slot', scan:state.scanId, slot:row.key, revision:inventory.revision,
            request_id:requestId});
        } catch (error) {
          const status = (error as {status?: number} | null)?.status;
          if (status && status < 500) throw error;
          started = await client.request<{task: Task}>('/api/task?request_id=' + encodeURIComponent(requestId))
            .catch(() => { throw new Error('控制回执未收到，请查看原任务和板卡状态。'); });
        }
        const result = await client.watchResult<Task, {serial?: string; verified_by?: string;
          diagnosis?: WiringDiagnosis}>(started.task, {key:''},
          task => {
            if (generation !== sequence || !present()) return;
            observe(task);
            id = task.id;
            if (task.progress?.phase === 'reading-board-serial') {
              state.status = 'USB 已核对，正在读取板载序列号…';
              draw();
            }
          }, present);
        if (!writable(inventory) || generation !== sequence) return;
        if (result?.serial !== row.serial) throw new Error('未取得已核验的板卡序列号');
        state.verifiedSlot = {row};
        state.status = tr('复位核对通过：') + row.serial
          + tr(result.verified_by === 'uart-echo' ? '（串口回显一致）' : '（USB 序列号一致，串口无回显）')
          + tr('。板卡仍停在下载模式（loader）。');
      } catch (error) {
        if (present() && generation === sequence) {
          id = showControlError(error, id);
        }
      } finally {
        state.busy = false;
        if (present()) {
          if (generation === sequence) state.details = id;
          draw();
        }
      }
    }

    // Verification addresses a slot. Reset is a separate, board-scoped task.
    // Pin both the fresh connection and the controller wiring used for reset.
    async function restoreOS(verified: {row: Slot}) {
      const {inventory, origin, scanId} = state, {row} = verified;
      const {serial} = row, generation = sequence;
      const current = () => writable(inventory) && generation === sequence && state.origin === origin
        && state.scanId === scanId && state.controller === controllerId(row) && allRows().includes(row);
      const ready = () => current() && state.verifiedSlot === verified && !state.changes.size
        && !batch.state.busy && !batch.state.repairing && !running(batch.state.task || {});
      if (!inventory?.revision || !scanId || !serial || state.busy || !ready()) return;
      if (!global.confirm(tr('确认复位回系统？') + '\n' + row.name + ' · ' + tr('槽位 ') + number(row)
          + '\n' + tr('已绑定板卡：') + serial) || !ready()) return;
      const client = createClient(global.DeckLabUI.fetch);
      const requestId = Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
        byte => byte.toString(16).padStart(2, '0')).join('');
      state.busy = true;
      state.status = '正在核对板卡连接和复位接线…';
      let submitted: WiringState['resetReceipt'];
      draw();
      try {
        const list = await client.request<DeviceReply>('/api/devices');
        if (!ready()) return;
        if (list.registry_degraded || list.devices?.some(board => board.registry_degraded)) {
          throw new Error('注册库响应慢，暂时无法写入，请等待恢复');
        }
        const matches = list.devices?.filter(board => board.serial === serial);
        if (matches?.length !== 1 || !matches[0].key || !matches[0].connection_id) {
          throw new Error('无法确定唯一的板卡连接，请重新核对接线。');
        }
        const target = {serial, key:matches[0].key, connection_id:matches[0].connection_id};
        const query = new URLSearchParams(target);
        const hardware = await client.request<Hardware>('/api/hardware?' + query);
        if (!ready()) return;
        if (!hardware.supported || !hardware.actions?.includes('reset') || !hardware.wiring?.revision || hardware.slot_handoff
            || hardware.providers?.reset === 'serial-driver') {
          throw new Error('当前接线无法复位，请检查板卡的复位控制和槽位绑定。');
        }
        const latest = await api<Inventory>({action:'list'});
        if (!ready()) return;
        if (latest.revision !== inventory.revision || !latest.bindings.some(binding => binding.origin === origin
            && binding.key === row.key && binding.serial === serial && !binding.suspended_on)) {
          throw new Error('接线或配置已更新，请重新打开');
        }
        state.verifiedSlot = undefined;
        state.details = undefined;
        state.status = '';
        const record: NonNullable<WiringState['resetReceipt']> = {serial, requestId, status:'正在提交复位请求…'};
        state.resetReceipt = submitted = record;
        const tracking = () => present() && state.resetReceipt === record;
        draw();
        const receipt = await client.start({...target, kind:'hardware-reset', actor:'web', request_id:requestId,
          wiring_revision:hardware.wiring.revision}, task => {
          if (record.taskId !== task.id) {
            record.taskId = task.id;
            record.status = '等待复位任务完成…';
            draw();
          }
        }, target, {query, requireMatchingSubmission:true, matches:task => task.targets?.length === 1
          && task.targets[0].serial === serial && task.targets[0].connection_id === target.connection_id}, tracking);
        if (tracking()) record.status = receipt?.control_result === 'acknowledged' ? '已发出复位，是否回到系统请看串口。'
          : receipt?.control_result === 'written' ? '串口命令已写入，尚未收到控制器确认。'
            : '控制回执未收到，请查看原任务和板卡状态。';
      } catch (error) {
        if (submitted && submitted === state.resetReceipt) {
          const failure = taskError(error);
          submitted.unknown = failure.submissionUnknown;
          submitted.status = failure.submissionUnknown ? '提交结果未知，请先在任务中检查记录。请求编号 ' : failure.message;
        } else if (current()) state.details = showControlError(error, state.details);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    async function save() {
      const inventory = state.inventory;
      if (!writable(inventory) || state.busy || !state.scanId || (unrecognized && !state.serial)) return;
      const rows = allRows();
      const changes = new Map(state.changes);
      const lines = rows.flatMap(row => {
        const change = changes.get(row.key);
        if (!change) return [];
        const prior = inventory.bindings.find(binding => binding.serial === change.serial
          && (binding.origin !== state.origin || binding.key !== row.key));
        const line = row.name + ' / ' + number(row) + ': ' + (wiringLabel(inventory, row.serial) || tr('未绑定')) + ' → ' + (wiringLabel(inventory, change.serial) || tr('未绑定'));
        const priorChange = prior?.origin === state.origin && changes.get(prior.key);
        if (!prior || priorChange && priorChange.serial !== change.serial) return [line];
        const controller = inventory.controllers.find(item => item.origin === prior.origin
          && item.id === prior.key.split('/')[0]);
        changes.set(row.key, {...change, move_from:{origin:prior.origin, key:prior.key}});
        return [line, tr('解除旧接线 · ') + (controller?.name || prior.key.split('/')[0])
          + ' / ' + prior.key.split('/')[1] + ' · ' + wiringLabel(inventory, change.serial)];
      });
      const moving = [...changes.values()].some(change => change.move_from);
      if (lines.length && (moving || !(confirmingHandoff(state) && changes.size === 1))
        && !global.confirm(lines.join('\n') + '\n\n' + tr('保存并立即应用这些接线？'))) return;
      state.busy = true;
      draw();
      try {
        await api({action:'save', revision:inventory.revision, scan:state.scanId, changes:Object.fromEntries(changes), ...portConnections(inventory)});
        onSaved();
        if (!writable(inventory)) return;
        if (state.guide) {
          state.token = '';
          await nextBoard('已保存接线，可选择下一块板。');
        } else if (present()) dialog.close();
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    async function applyLocal(remove: boolean) {
      const {inventory, local: draft} = state;
      if (!writable(inventory) || state.busy || state.changes.size || state.resetReceipt?.unknown) return;
      let payload: object;
      if (remove) {
        if (!savedLocal(inventory, draft.serial)
          || !global.confirm(tr('移除开发板 ') + wiringLabel(inventory, draft.serial) + tr(' 的串口接线？'))) return;
        payload = {action:'remove-serial', revision:inventory.revision, serial:draft.serial};
      } else {
        if (!canSaveLocal(inventory, draft)) return;
        const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
        if (!controller) return;
        payload = {action:'save-serial', revision:inventory.revision, controller_key:controller.key,
          connection_id:controller.connection_id, serial:draft.serial, slot:draft.slot, allow_agent:draft.allowAgent};
      }
      sequence++;
      state.busy = true;
      state.status = '';
      draw();
      try {
        await api({...payload, ...portConnections(inventory)});
        onSaved();
        if (!writable(inventory)) return;
        if (state.guide) await nextBoard(remove ? '已移除接线。' : '已保存接线，可选择下一块板。');
        else if (present()) dialog.close();
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    async function replaceController() {
      const {inventory, local: draft} = state;
      const blocked = () => state.busy || batch.state.busy || state.changes.size || state.resetReceipt?.unknown;
      if (!writable(inventory) || state.guide || state.controlOnly || inventory.handoff || blocked()) return;
      const group = replacementGroup(inventory, draft);
      if (!group) return;
      const {controller, slots, labels} = group;
      if (!global.confirm([tr('确认将以下接线迁到新控制器？'), controller.label + ' · ' + controller.port,
        ...labels].join('\n')) || !writable(inventory) || state.local !== draft || blocked()) return;
      const generation = ++sequence;
      state.busy = true;
      state.status = '正在保存接线…';
      draw();
      const fetcher = global.DeckLabUI.fetch.bind(global.DeckLabUI);
      try {
        const result = await timedWiring<{ok: boolean; revision: string}>(fetcher, {
          action:'replace-serial', revision:inventory.revision, controller_key:controller.key,
          connection_id:controller.connection_id, replacement_slots:slots,
        }, 15000);
        if (!result?.ok || !result.revision || result.revision === inventory.revision) throw new Error();
      } catch (error) {
        if (!present() || generation !== sequence) return;
        const status = (error as {status?: number})?.status;
        if (status && status >= 400 && status < 500) {
          state.status = errorText(error);
          return;
        }
        // The write may already be committed. Only read the original wiring.
        const current = await timedWiring<Inventory>(fetcher, {action:'list', serial:state.serial}, 8000)
          .then(after => replacementConfirmed(inventory, after, group)).catch(() => false);
        if (!present() || generation !== sequence) return;
        if (!current) {
          state.inventory = null;
          state.status = '无法确认是否保存成功，请重新打开接线核对。';
          return;
        }
      } finally {
        state.busy = false;
        if (present()) draw();
      }
      onSaved();
      if (writable(inventory)) dialog.close();
    }

    async function saveNumber() {
      const {inventory, local: draft} = state;
      const controller = inventory?.serial_controllers?.find(item => item.key === draft.controller);
      if (!writable(inventory) || !controller || state.busy || state.changes.size
        || !/^[1-9][0-9]{0,3}$/.test(draft.controllerNumber)) return;
      const number = Number(draft.controllerNumber);
      state.busy = true;
      draw();
      try {
        const saved = await api<{revision: string}>({action:'number-serial', revision:inventory.revision,
          controller_key:controller.key, connection_id:controller.connection_id, number});
        if (!writable(inventory)) return;
        inventory.revision = saved.revision;
        controller.number = number;
        controller.label = 'ESPHome #' + number;
        clearScan();
        state.status = '已保存控制板编号';
        onSaved();
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    function autoScan() {
      if (state.origin && (state.controller || !state.controllers.length)) return scan('discover');
    }

    const actions: WiringActions = {
      close: () => dialog.close(),
      origin: value => {
        if (state.origin === value.trim()) return;
        batch.clearSelection();
        state.origin = value.trim();
        state.token = '';
        state.controller = '';
        state.controllers = (state.inventory?.controllers || []).filter(item => item.origin === state.origin);
        clearScan();
        state.status = '';
        draw();
      },
      token: value => { state.token = value; clearScan(); state.status = ''; draw(); },
      scan,
      controller: value => {
        if (state.controller === value) return;
        batch.clearSelection();
        // The token entered for the first discovery must be explicitly assigned.
        // Switching from an already selected controller never carries its token.
        if (state.controller) state.token = '';
        state.controller = value;
        clearScan();
        state.status = '';
        draw();
        if (value && (state.token || state.controllers.some(item => item.id === value && item.credential_saved))) {
          void scan('discover');
        }
      },
      filter: value => { state.query = value.trim().toLowerCase(); draw(); },
      pending: (row, selected, allowed) => { pending(row, selected, allowed); updateDraft(); draw(); },
      bind: row => { bind(row); updateDraft(); draw(); },
      undo: () => { state.changes.clear(); updateDraft(); draw(); },
      identify,
      controlLocal,
      identifyLocal: () => identify(),
      verify,
      restoreOS,
      save,
      local: patch => {
        state.verifiedSlot = undefined;
        const previous = state.local;
        if (patch.serial === undefined) state.local = {...state.local, ...patch};
        else {
          const draft = localDraft(state.inventory, patch.serial);
          const {controller, controllerNumber} = state.local;
          state.local = controller ? {...draft, controller, controllerNumber,
            slot:draft.controller === controller ? draft.slot : null} : draft;
        }
        // A pairing belongs to the controller it was made on. The slot is
        // compared when the form renders, so switching slots keeps a record
        // that still matches.
        if (state.local.controller !== previous.controller) {
          state.localPairing = undefined;
        }
        if (state.local.controller !== previous.controller && unrecognized?.connection_id) {
          loadSlotDiagnoses(allRows());
        }
        state.status = '';
        draw();
      },
      saveLocal: () => applyLocal(false),
      replaceController,
      saveNumber,
      removeLocal: () => applyLocal(true),
      editSerial: serial => {
        showEditors();
        state.local = localDraft(state.inventory, serial);
        state.status = '';
        draw();
        dialog.querySelector<HTMLElement>('#wiring-local-board')?.focus();
      },
      editNetwork: async binding => {
        if (state.busy || state.changes.size || !state.inventory) return;
        showEditors();
        state.origin = binding.origin;
        state.controller = binding.key.split('/')[0];
        state.controllers = state.inventory.controllers.filter(item => item.origin === state.origin);
        state.token = '';
        state.networkOpen = true;
        const expected = sequence + 1;
        if (!(await scan('discover')) && present() && sequence === expected && await scan('saved')) {
          state.status = '控制器暂不可用。仍可修改 AI 权限或解除现有接线。';
          draw();
        }
        dialog.querySelector<HTMLElement>('.wiring-network summary')?.focus();
      },
      network: open => {
        if (open === state.networkOpen) return;
        state.networkOpen = open;
        draw();
        if (open && !state.scanId) void autoScan();
      },
      details: openTaskDetails ?? undefined,
      guideStep: showGuideStep,
      guideOpenConsole: port => {
        const snapshot = state.guide?.first;
        if (!present() || !canOpenPort(state) || snapshot?.state !== 'ready' || !snapshot.ports.includes(port) ||
            !firstBoards?.current(port)) return;
        // Never redirect away from a terminal if a late HTTPS probe succeeds.
        finishAccess();
        dialog.close();
        firstBoards.open(port.key);
      },
      guideOpenUSB: view => {
        const snapshot = state.guide?.first;
        if (!present() || !firstBoards || !canOpenPort(state) || snapshot?.state !== 'ready' || !snapshot[view]) return;
        if (view === 'topology' && snapshot.ports.length) return;
        finishAccess();
        dialog.close();
        firstBoards.openUSB(view);
      },
      guideRefreshConsole: () => {
        if (present() && state.guide?.step === 'access') firstBoards?.retry();
      },
      guideRetryHTTPS: async () => {
        const guide = state.guide;
        if (!guide || guide.leaving || !canLeave(guide.httpsOrigin)) return;
        if (!guide.httpsReady) return refreshAccess();
        const target = guide.httpsOrigin, generation = accessGeneration;
        const current = () => present() && generation === accessGeneration && guide.httpsOrigin === target && canLeave(target);
        guide.leaving = true;
        guide.accessStatus = guide.httpsHandoff ? '正在转到工位 HTTPS，保留本次登录。' : '正在转到工位 HTTPS，登录后继续接线。';
        draw();
        if (!guide.httpsHandoff) return global.location.assign(target + '/?setup=wiring');
        const proof = await probeSetupHTTPS(global, target);
        if (proof && await continueSetupHTTPS(global, proof, current)) return;
        guide.leaving = false;
        guide.httpsReady = false;
        if (current()) void refreshAccess();
      },
      guideMultiple: multiple => {
        if (!state.guide || state.busy) return;
        state.guide.multiple = multiple;
        draw();
      },
      guidePhoto: photo => {
        if (!state.guide || state.busy) return;
        state.guide.photo = photo;
        draw();
        const body = dialog.querySelector?.('.wiring-body');
        if (body) body.scrollTop = 0;
        dialog.querySelector?.<HTMLElement>('[data-photo][aria-pressed=true]')?.focus({preventScroll:true});
      },
      get guideIdentify() {
        if (!serialIdentify?.allowed()) return undefined;
        return () => {
          if (!present() || state.guide?.step !== 'identify' || state.guide.verified || state.guide.paired ||
              state.busy || degraded || state.changes.size || state.local.slot !== null) return;
          serialIdentify.open({single:!state.guide.multiple, onFinished:refreshIdleGuide});
        };
      },
      guideStationName: name => {
        if (!state.guide || state.guide.enrolling) return;
        state.guide.stationName = name;
      },
      guideEnroll: async () => {
        const guide = state.guide;
        const name = guide?.stationName?.trim();
        if (!guide?.selfEnrollment || guide.enrolled || guide.enrolling || !name) return;
        accessGeneration++;
        global.clearTimeout(accessTimer);
        guide.enrolling = true;
        guide.accessFailed = false;
        guide.enrollmentError = '';
        guide.accessStatus = '正在登记工位…';
        draw();
        try {
          const response = await global.DeckLabUI.fetch('/api/fleet-node', {method:'POST',
            headers:{'Content-Type':'application/json'}, body:JSON.stringify({action:'self-enroll', name})});
          const result = await response.json();
          if (!response.ok || result.enrolled !== true) throw new Error(result.error || '无法登记工位');
          guide.enrolled = true;
          guide.registeredName = typeof result.name === 'string' ? result.name : name;
          guide.accessStatus = '工位已登记，正在申请 HTTPS 证书。';
        } catch (error) {
          guide.accessStatus = guide.enrollmentError = errorText(error);
        } finally {
          guide.enrolling = false;
          if (present()) {
            draw();
            void refreshAccess();
          }
        }
      },
      guideRenameDraft: name => {
        const guide = state.guide;
        if (!guide || guide.renaming) return;
        guide.renameDraft = name ?? undefined;
        guide.renameError = '';
        draw();
        // A cancelled rename resumes the checks it paused.
        if (name === null) void refreshAccess();
      },
      guideRename: async () => {
        const guide = state.guide;
        const name = guide?.renameDraft?.trim().toLowerCase();
        if (!guide?.selfEnrolled || guide.renaming || guide.reopenStation || !name || guide.fleetRevision === undefined) return;
        if (name === guide.registeredName) {
          guide.renameDraft = undefined;
          draw();
          return;
        }
        accessGeneration++;
        global.clearTimeout(accessTimer);
        guide.renaming = true;
        guide.renameError = '';
        draw();
        let unknown = true;
        try {
          const response = await global.DeckLabUI.fetch('/api/fleet-node', {method:'POST',
            headers:{'Content-Type':'application/json'},
            body:JSON.stringify({action:'rename', name, revision:guide.fleetRevision})});
          const result = await response.json();
          unknown = response.status >= 500 || response.status === 408 || response.status === 410 || response.ok && result.name !== name;
          if (!response.ok || result.name !== name) throw new Error(result.error || '无法修改工位名称');
          guide.registeredName = guide.stationName = name;
          guide.fleetRevision = result.revision;
          guide.renameDraft = undefined;
          // The current hostname can already point at another station. Do
          // not poll it for the result or transfer any login to a guessed URL.
          if (result.station_origin_retired === true) {
            guide.reopenStation = 'renamed';
            return;
          }
          // The center signs at most once a minute, so a rename right after enrollment waits for the next slot.
          guide.refreshUntil = Date.now() + 90000;
          guide.retiredOrigin = guide.httpsOrigin && isDomainOrigin(guide.httpsOrigin) ? guide.httpsOrigin : undefined;
          guide.secureTries = 0;
          guide.accessStatus = '工位名称已修改，正在按新名称换发 HTTPS 证书。';
        } catch (error) {
          guide.renameError = errorText(error);
          if (unknown && (guide.previousIP || guide.httpsOrigin === global.location.origin && guide.secure
            && isDomainOrigin(guide.httpsOrigin))) guide.reopenStation = 'unknown';
        } finally {
          guide.renaming = false;
          if (present()) {
            draw();
            if (!guide.reopenStation) void refreshAccess();
          }
        }
      },
      guideBay: (layer, start) => {
        const guide = state.guide;
        if (!guide?.plan || state.busy || !guide.plan.bays[layer-1] || guide.plan.bays[layer-1] === 'empty') return;
        guide.diagramBay = layer;
        guide.wiringMode = undefined;
        // A jump from the status monitor refers to the planned PCB1 socket.
        if (guide.step === 'overview') delete guide.diagramChanges?.[layer];
        if (start) {
          guide.photo = 'place';
          if (guide.step === 'identify') return showGuideStep('connect');
        }
        draw();
        if (start) focusGuide();
      },
      guideDiagram: (board, mode, standalone) => {
        const guide = state.guide;
        if (!guide || state.busy) return;
        if (standalone || !guide.diagramBay) guide.diagramBay = 0;
        (guide.diagramChanges ??= {})[guide.diagramBay] = {board, mode};
        guide.wiringMode = undefined;
        if (mode === 'serial' && guide.photo !== 'place') guide.photo = 'uart';
        draw();
      },
      guideRestore: () => {
        const guide = state.guide;
        if (!guide?.diagramBay || state.busy) return;
        delete guide.diagramChanges?.[guide.diagramBay];
        guide.wiringMode = undefined;
        draw();
      },
      guideRefresh: () => refreshGuide('已刷新串口和控制器。'),
      guideChoose: key => {
        const guide = state.guide;
        if (!guide || state.busy || guide.verified || state.changes.size) return;
        // Choosing a console starts a new attempt; the old pairing stays in
        // the history until the new task either pairs or binds again.
        guide.paired = undefined;
        const uart = state.inventory?.pending_uarts?.find(item => item.key === key);
        guide.pendingKey = uart?.key || '';
        unrecognized = uart ? {key:uart.key, connection_id:uart.connection_id} : null;
        targetPort = uart?.port;
        state.local = {...state.local, serial:'', slot:null};
        state.localPairing = undefined;
        loadSlotDiagnoses(allRows());
        state.status = '';
        draw();
      },
    };
    function draw() {
      // List and watch replies can arrive in either order. Reconcile only
      // the same running task, using the normal history identity checks.
      const watched = batch.state.task;
      if (watched?.id) {
        const task: TaskRecord = {...watched, id:watched.id};
        for (const row of allRows()) {
          const prior = state.diagnoses?.get(row.key);
          if (prior?.taskId !== task.id || terminal(prior.taskState)) continue;
          const receipt = rowReceipt(task, row);
          if (running(task) && ((task.updated || task.created || 0) < (prior.updated || 0)
              || prior.status !== 'probed' || receipt?.status === 'probed')) continue;
          if (receipt) rememberDiagnosis(row.key, task, row, receipt);
          else if (!running(task)) state.diagnoses?.delete(row.key);
        }
      }
      render(h(WiringDialog, {title, state, actions, unrecognized:!!unrecognized, targetPort, batch}), dialog);
    }

    const checkRack = () => {
      if (document.visibilityState === 'visible' && present() && !degraded && state.guide?.step === 'overview') {
        void state.guide.rackStorage?.checkVersion();
      }
    };
    if (guided) document.addEventListener('visibilitychange', checkRack);
    let stopFirst:(() => void) | undefined;
    function watchFirstStep() {
      stopFirst?.();
      stopFirst = undefined;
      const guide = state.guide;
      if (guide?.step !== 'access' || !firstBoards) return;
      stopFirst = firstBoards.watch(value => {
        if (!present() || guide.step !== 'access' || JSON.stringify(guide.first) === JSON.stringify(value)) return;
        guide.first = value;
        draw();
      });
    }
    function dispose() {
      if (active?.dialog !== dialog) return;
      active = null;
      refresh = undefined;
      stopFirst?.();
      document.removeEventListener('visibilitychange', checkRack);
      finishAccess();
      batch.dispose();
      state.token = '';
      if (guided) global.clearTimeout(accessTimer);
      render(null, dialog);
      dialog.remove();
    }
    dialog.addEventListener('close', dispose);
    draw();
    dialog.showModal();
    watchFirstStep();
    if (guided) void refreshAccess();
    refresh = () => {
      if (degraded) {
        state.verifiedSlot = undefined;
        draw();
        return;
      }
      // Never submit a pre-outage draft against a newly read revision.
      clearScan();
      state.serial = serial || '';
      state.inventory = null;
      state.origin = state.token = state.status = state.controller = '';
      state.controllers = [];
      state.localPairing = undefined;
      state.pairings?.clear();
      state.diagnoses?.clear();
      if (state.guide) {
        state.guide.verified = state.guide.paired = undefined;
        state.guide.pendingKey = state.serial = '';
        unrecognized = null;
        targetPort = undefined;
      }
      batch.clearSelection();
      draw();
      void load(true);
    };
    await load(false);

    function initLayout(snapshot: RackPreferences) {
      const guide = state.guide;
      if (!guide || guide.rackStorage) return;
      Object.assign(guide, initialRackPlan(snapshot));
      guide.rackStorage = new RackStorage(snapshot, data =>
        timedWiring<RackPreferences>(global.DeckLabUI.fetch.bind(global.DeckLabUI), data, 8000),
        () => {
          pendingRack = guide.rackStorage?.pending;
          // A whole-page navigation would drop edits queued behind the first
          // write. The dialog itself can safely close while the queue drains.
          if (pendingRack) global.addEventListener('beforeunload', warnPendingRack);
          else global.removeEventListener('beforeunload', warnPendingRack);
          if (present()) draw();
        });
    }

    async function load(recovering: boolean) {
      const generation = sequence;
      try {
        // Closing the viewer does not cancel the last edit. On an immediate
        // reopen, wait for its receipt before asking for the saved layout.
        if (state.guide && pendingRack) {
          await pendingRack;
          if (!present() || generation !== sequence) return;
        }
        const inventory = await api<Inventory>({action:'list', serial:state.serial});
        if (!present() || generation !== sequence) return;
        if (!inventory || ![inventory.boards, inventory.controllers, inventory.bindings, inventory.connections].every(Array.isArray)) {
          throw new Error('工位接线信息不完整，请稍后重新打开接线指引。');
        }
        if (fixed) {
          const port = inventory.managed_ports?.find(item => item.key === fixed.key && item.connection_id === fixed.connection_id);
          if (!port) {
            state.status = '设备连接已变化，请重新选择设备';
            draw();
            return;
          }
          state.serial = port.port_ref;
          title = tr('绑定控制槽位') + ' · ' + wiringLabel(inventory, port.port_ref);
        }
        const attachedController = inventory.serial_controllers?.find(item => item.key === unrecognized?.key
          && item.connection_id === unrecognized?.connection_id);
        if (recovering && unrecognized && !attachedController && !inventory.pending_uarts?.some(item =>
          item.key === unrecognized?.key && item.connection_id === unrecognized.connection_id)) {
          state.status = '设备连接已变化，请重新选择设备';
          draw();
          return;
        }
        state.inventory = inventory;
        state.local = localDraft(inventory, state.serial);
        initLayout(inventory);
        const guide = state.guide;
        if (!recovering && guide?.plan && guide.diagramBay === undefined) {
          guide.diagramBay = wiringMode(state) === 'serial' ? 0 : firstDiagramBay(guide.plan);
        }
        if (controlOnly) {
          // This shortcut never resumes a batch or scans network controllers.
          draw();
          return;
        }
        if (attachedController) {
          unrecognized = null;
          state.local.controller = attachedController.key;
          state.local.controllerNumber = attachedController.number?.toString() || '';
        }
        state.networkOpen = !inventory.serial_controllers || (!state.stationOverview &&
          (!!unrecognized || !(inventory.serial_controllers.length || inventory.serial_bindings?.length)));
        if (unrecognized?.connection_id) loadSlotDiagnoses(allRows());
        const bound = inventory.bindings.find(row => state.serial && row.serial === state.serial)
          || inventory.handoff;
        state.origin = bound?.origin || inventory.connections[0] || '';
        state.controller = bound?.key.split('/')[0] || '';
        if (hint) {
          // Navigate only to a still-saved binding. A missing match must not
          // fall through to the first origin or trigger a controller scan.
          const matches = inventory.bindings.filter(row => row.serial === hint.serial);
          const row = matches[0];
          const controller = hint.key.split('/')[0];
          const known = matches.length === 1 && !row.suspended_on && row.origin === hint.origin && row.key === hint.key
            && !inventory.serial_bindings?.some(item => item.serial === hint.serial)
            && inventory.connections.includes(row.origin)
            && inventory.controllers.some(item => item.origin === row.origin && item.id === controller);
          state.networkOpen = true;
          state.origin = known ? row.origin : '';
          state.controller = known ? controller : '';
          state.status = known ? 'SN ' + row.serial + ' · ' + row.origin + ' · ' + row.key + ' · ' + tr('请读取槽位并核对后自行选择。')
            : tr('无法确认原接线。请重新选择地址、控制器和槽位。');
        }
        state.controllers = (inventory.controllers || []).filter(item => item.origin === state.origin);
        draw();
        if (state.stationOverview && !state.guide) void batch.resume(inventory, id => endedBatchIds.includes(id));
        if (state.networkOpen && !hint && !guided) await autoScan();
      } catch (error) {
        if (present() && generation === sequence) {
          initLayout({rack_unavailable:true});
          state.status = errorText(error);
          draw();
        }
      }
    }
  }
  const openGuide = (details?: (id: string) => void, step: 'access' | 'wiring' | 'status' = 'access', firstSetup = false) =>
    open(null, null, details, undefined, step, firstSetup);
  return {open, openGuide, setDegraded(value: boolean) {
    if (degraded === value) return;
    degraded = value;
    refresh?.();
  }};
}
