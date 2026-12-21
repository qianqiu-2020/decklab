import {active as running, createClient, taskError} from '../tasks/client';
import type {Hardware} from '../board-control/model';
import type {DeviceReply} from '../device-directory/model';
import type {SerialIdentify} from '../device-directory/serial-identify';
import {controllerId, number, savedLocal, localDraft, canUseLocalSlot, canSaveLocal, confirmingHandoff, groupSlots, wiringMode,
  initialAllowAgent, portConnections, wiringLabel,
  localSlotKey, type Binding, type Slot, type Inventory, type Scan, type ScanSource, type WiringState, type WiringActions,
  type SlotDiagnosis, type WiringDiagnosis, type Pairing, type WiringGuide} from './model';
import {requestWiring} from './client';
import {createBatchPanel, type BatchReceipt} from './batch';
import {WiringDialog} from './view';
import {initialRackPlan} from './station-layout';
import type {WatchRack} from './station-status';


/* A draft belongs to a single scan and controller origin. */
export function createControlSlots(browser: Window, onSaved: () => void, serialIdentify?: SerialIdentify, watchRack?: WatchRack) {
  interface PendingDevice {key: string; connection_id: string; managed?: boolean}
  interface TaskRecord {
    id: string;
    kind?: string;
    request_id?: string;
    targets?: {connection_id?: string}[];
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
    progress?: {phase?: string};
  }
  const global = browser, secureTryLimit = 19;
  const {h, render} = global.preact;
  const tr = (text: string) => global.DeckLabI18n?.translate(text) ?? text;
  const api = <T>(data: object) => requestWiring<T>(global.DeckLabUI.fetch.bind(global.DeckLabUI), data);
  let degraded = false;
  let refresh: (() => void) | undefined;
  let active: HTMLDialogElement | null = null;

  function errorText(error: unknown): string {
    return error instanceof Error ? error.message : String(error);
  }

  async function open(source?: string | Binding | null, unrecognized?: PendingDevice | null,
    openTaskDetails?: ((id: string) => void) | null, targetPort?: string, guideStep?: 'access' | 'wiring' | 'status', secureAutomatically = false) {
    if (active) return;
    const serial = typeof source === 'string' ? source : '';
    const hint = source && typeof source === 'object' ? source : null;
    const guided = !!guideStep;
    const dialog = document.createElement('dialog');
    active = dialog;
    dialog.className = guided ? 'wiring-dialog wiring-onboarding' : 'wiring-dialog';
    dialog.setAttribute('aria-labelledby', 'wiring-title');
    document.body.appendChild(dialog);
    const fixed = unrecognized?.managed ? unrecognized : null;
    let title = guided ? '工位初始化向导' : serial ? '绑定控制槽位 · ' + serial : '工位接线';
    const state: WiringState = {get degraded() { return degraded; }, inventory:null, serial:serial || '', origin:'', token:'', scanId:'',
      groups:null, changes:new Map(), controller:'', controllers:[], query:'', handoff:null, busy:false, status:'',
      local:localDraft(null, serial || ''), networkOpen:true, stationOverview:!serial && !unrecognized,
      diagnoses:new Map(), pairings:new Map()};
    if (guideStep) state.guide = {...initialRackPlan(), watchRack, showRackStatus:guideStep === 'status',
      autoSecure:secureAutomatically, step:guideStep === 'access' ? 'access' : 'overview',
      accessStatus:'正在查询中心登记和 HTTPS…', httpsOrigin:'', pendingKey:''};
    if (fixed) unrecognized = null;
    let sequence = 0, revisionRequest = 0, historyRequest = 0;
    let accessTimer = 0, checkingAccess = false, accessGeneration = 0;
    const present = () => active === dialog && dialog.open;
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

    function managedOrigins(values: unknown): string[] {
      if (!Array.isArray(values)) return [];
      return [...new Set(values.filter((value): value is string => {
        if (typeof value !== 'string') return false;
        try {
          const url = new URL(value);
          return url.protocol === 'https:' && url.origin === value;
        } catch (_) { return false; }
      }))];
    }

    function isDomainOrigin(origin: string) {
      const host = new URL(origin).hostname;
      return !host.includes(':') && !/^[\d.]+$/.test(host);
    }

    /* Any response, even an opaque one, shows that this browser resolves the
       station's name and trusts its certificate. Navigating without knowing
       would strand the user on a browser error page. */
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
      return !!guide?.autoSecure && !!origin && global.location.protocol === 'http:' && guide.step === 'access'
        && origin !== guide.retiredOrigin && guide.renameDraft === undefined && !guide.renaming
        && !state.busy && !state.changes.size && !guide.pendingKey && !guide.verified;
    }

    async function refreshAccess() {
      const guide = state.guide;
      if (!guide || !present() || checkingAccess || guide.enrolling || guide.leaving) return;
      global.clearTimeout(accessTimer);
      checkingAccess = true;
      const generation = accessGeneration;
      try {
        const fetch = global.DeckLabUI.fetch.bind(global.DeckLabUI);
        const [access, enrollment] = await Promise.all([fetch('/api/access'), fetch('/api/fleet-node')]);
        const [info, fleet] = await Promise.all([access.ok ? access.json() : null, enrollment.ok ? enrollment.json() : null]);
        if (!present() || generation !== accessGeneration) return;
        guide.httpsLocalOnly = info?.https_local_only === true;
        const origins = guide.httpsLocalOnly ? [] : managedOrigins(info?.managed_https_origins);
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
        if (guide.httpsOrigin !== address) guide.secureTries = 0;
        guide.httpsOrigin = address;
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
        if (address) guide.accessStatus = '中心签发的证书已加载。';
        else if (registrationError) guide.accessStatus = registrationError;
        else if (guide.accessFailed) guide.accessStatus = '暂时无法读取登记状态，仍可在本机继续接线。';
        else if (guide.enrolled && guide.httpsLocalOnly) guide.accessStatus = certificateNotice || '';
        else if (guide.enrolled) guide.accessStatus = certificateNotice || '工位已登记，正在申请 HTTPS 证书。';
        else if (guide.selfEnrollment) guide.accessStatus = '填写工位名称后，DeckLab 会用当前 IP 自动登记。';
        else guide.accessStatus = '可在系统配置的资源共享页登记中心。';
        if (canLeave(address)) {
          const unreachable = '证书已签发，但这个浏览器暂时打不开工位 HTTPS。请检查网络，并确认浏览器已信任组织的根证书。可以先在本机接线。';
          // Allow the center’s 60 s negative DNS cache entry to expire,
          // plus three more 4 s intervals before switching login origins.
          const waiting = '证书已签发，正在等待工位域名生效。约一分钟后仍无法连接时，会尝试证书中的 IP 地址。';
          const waitForName = origins.length > 1 && isDomainOrigin(address)
            && (guide.secureTries ?? 0) < secureTryLimit - 1;
          guide.accessStatus = guide.secureTries ? (waitForName ? waiting : unreachable)
            : '证书已签发，正在确认这个浏览器能打开工位 HTTPS…';
          draw();
          let reachable = await reaches(address) ? address : '';
          // The center can sign a station name and its IP before local DNS
          // learns the name. Only try addresses covered by the same certificate.
          if (!reachable && !waitForName && present() && generation === accessGeneration && canLeave(address)) {
            const alternatives = origins.filter(origin => origin !== address && canLeave(origin));
            const checked = await Promise.all(alternatives.map(async origin => await reaches(origin) ? origin : ''));
            reachable = checked.find(Boolean) || '';
          }
          if (!present() || generation !== accessGeneration) return;
          if (!canLeave(reachable || address)) guide.accessStatus = '中心签发的证书已加载。';
          else if (reachable) {
            guide.leaving = true;
            guide.httpsOrigin = reachable;
            guide.accessStatus = '正在转到工位 HTTPS，登录后继续接线。';
            global.location.assign(reachable + '/?setup=wiring');
          } else {
            guide.secureTries = (guide.secureTries ?? 0) + 1;
            guide.accessStatus = waitForName ? waiting : unreachable;
          }
        }
      } catch (_) {
        if (generation === accessGeneration) {
          guide.accessFailed = true;
          guide.accessStatus = guide.enrollmentError || '暂时无法读取登记状态，仍可在本机继续接线。';
        }
      } finally {
        checkingAccess = false;
        if (present() && !guide.enrolling) {
          draw();
          const retrySecure = !!guide.secureTries && guide.secureTries < secureTryLimit && canLeave(guide.httpsOrigin);
          const waitingForCertificate = !guide.httpsOrigin && !(guide.enrolled && guide.httpsLocalOnly);
          if (!guide.leaving && (waitingForCertificate || guide.accessFailed || retrySecure
              || Date.now() < (guide.refreshUntil ?? 0))) {
            accessTimer = global.setTimeout(refreshAccess, generation === accessGeneration ? 4000 : 0);
          }
        }
      }
    }

    function showGuideStep(step: WiringGuide['step']) {
      const guide = state.guide;
      if (!guide || state.busy || guide.leaving) return;
      if (step === 'access') void refreshAccess();
      if (guide.step === step) return;
      if (step === 'connect' && (guide.step === 'rack' || !guide.photo)) guide.photo = 'place';
      guide.step = step;
      // Never redirect in the middle of wiring, even if a certificate arrives late.
      if (step !== 'access') guide.autoSecure = false;
      draw();
      const body = dialog.querySelector?.('.wiring-body');
      if (body) body.scrollTop = 0;
      dialog.querySelector?.<HTMLElement>('#wiring-guide-step-title')?.focus({preventScroll:true});
      if (step === 'identify') refreshIdleGuide();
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
      const selectedNumber = state.local.controllerNumber;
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
      if (controller) state.local = {...state.local, controller:controller.key, controllerNumber:selectedNumber};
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

    async function identify(row?: Slot) {
      const {inventory, local:draft} = state;
      if (!writable(inventory) || state.busy || !unrecognized || state.serial) return;
      let selection: object, confirmation: string;
      if (row) {
        if (!allRows().includes(row) || !state.scanId || row.occupied_online || !row.entities['enter-download']) return;
        selection = {action:'identify-slot', scan:state.scanId, slot:row.key};
        confirmation = tr('确认让 ') + row.name + ' · ' + tr('槽位 ') + number(row) + tr(' 进入下载模式？板卡会复位。');
      } else {
        if (!canUseLocalSlot(inventory, draft)) return;
        const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
        if (!controller) return;
        selection = {action:'identify-serial-slot', controller_key:controller.key,
          controller_connection_id:controller.connection_id, slot:draft.slot};
        confirmation = tr('确认让 ') + (controller.label || controller.key) + ' · ' + tr('槽位 ') + draft.slot
          + tr(' 进入下载模式？板卡会复位。');
      }
      if (!global.confirm(confirmation + (targetPort ? '\n' + tr('目标板串口：') + targetPort : ''))) return;
      state.verifiedSlot = undefined;
      const client = createClient(global.DeckLabUI.fetch);
      const requestId = Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
        byte => byte.toString(16).padStart(2, '0')).join('');
      state.busy = true;
      state.details = undefined;
      state.status = '正在等待板卡进入下载模式并核对串口…';
      draw();
      const diagnosisKey = row ? row.key : localSlotKey(draft.controller, draft.slot);
      const observe = liveSlotObserver(diagnosisKey, row, requestId);
      const generation = sequence;
      let id: string | undefined;
      try {
        let started: {task: Task};
        try {
          started = await api({...selection, revision:inventory.revision, request_id:requestId, ...unrecognized});
        } catch (error) {
          const status = (error as {status?: number} | null)?.status;
          if (status && status < 500) throw error;
          started = await client.request<{task: Task}>('/api/task?request_id=' + encodeURIComponent(requestId))
            .catch(() => { throw new Error('控制回执未收到，请查看原任务和板卡状态。'); });
        }
        const result = await client.watchResult<Task, {serial?: string; flash_usb?: string; paired?: Pairing;
          diagnosis?: WiringDiagnosis; slot_binding?: {state?: string; message?: string}}>(started.task, {key:''}, task => {
          if (generation !== sequence || !present()) return;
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
          state.status = '已识别 ' + state.serial + '。核对槽位后点击保存串口接线。';
        }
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
        if (!hardware.supported || !hardware.actions?.includes('reset') || !hardware.wiring?.revision || hardware.slot_handoff) {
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
      if (!writable(inventory) || state.busy || state.changes.size) return;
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
        if (!guide?.selfEnrolled || guide.renaming || !name || guide.fleetRevision === undefined) return;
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
        try {
          const response = await global.DeckLabUI.fetch('/api/fleet-node', {method:'POST',
            headers:{'Content-Type':'application/json'},
            body:JSON.stringify({action:'rename', name, revision:guide.fleetRevision})});
          const result = await response.json();
          if (!response.ok || result.name !== name) throw new Error(result.error || '无法修改工位名称');
          guide.registeredName = guide.stationName = name;
          guide.fleetRevision = result.revision;
          guide.renameDraft = undefined;
          // The center signs at most once a minute, so a rename right after enrollment waits for the next slot.
          guide.refreshUntil = Date.now() + 90000;
          guide.retiredOrigin = guide.httpsOrigin;
          guide.secureTries = 0;
          guide.accessStatus = '工位名称已修改，正在按新名称换发 HTTPS 证书。';
        } catch (error) {
          guide.renameError = errorText(error);
        } finally {
          guide.renaming = false;
          if (present()) {
            draw();
            void refreshAccess();
          }
        }
      },
      guideBay: layer => {
        const guide = state.guide;
        if (!guide?.plan || !guide.plan.bays[layer-1] || guide.plan.bays[layer-1] === 'empty') return;
        guide.diagramBay = guide.plan.focus = layer;
        draw();
      },
      guideDiagram: (boardType, mode) => {
        if (!state.guide) return;
        state.guide.diagramBay = undefined;
        if (state.guide.plan) state.guide.plan.focus = 0;
        state.guide.boardType = boardType;
        state.guide.wiringMode = mode;
        if (mode === 'serial' && state.guide.photo !== 'place') state.guide.photo = 'uart';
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

    dialog.addEventListener('close', () => {
      batch.dispose();
      state.token = '';
      if (guided) global.clearTimeout(accessTimer);
      if (active === dialog) { active = null; refresh = undefined; }
      render(null, dialog);
      dialog.remove();
    });
    draw();
    dialog.showModal();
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

    async function load(recovering: boolean) {
      const generation = sequence;
      try {
        const inventory = await api<Inventory>({action:'list', serial:state.serial});
        if (!present() || generation !== sequence) return;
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
          state.status = errorText(error);
          draw();
        }
      }
    }
  }
  const openGuide = (details?: (id: string) => void, step: 'access' | 'wiring' | 'status' = 'access', secureAutomatically = false) =>
    open(null, null, details, undefined, step, secureAutomatically);
  return {open, openGuide, setDegraded(value: boolean) {
    if (degraded === value) return;
    degraded = value;
    refresh?.();
  }};
}
