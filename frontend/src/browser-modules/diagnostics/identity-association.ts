/* Human confirmation of a live serial connection's association with an archived device. */
interface View {key: string; serial?: string; connectionId?: string}
interface Board {key: string; dev?: string; by_path?: string; serial?: string; alive?: boolean; connection_id?: string}
interface Receipt {ok?: boolean; error?: string; serial?: string; device_key?: string; ips?: string[]; identified?: boolean; sshd?: string}
interface Offer {
  nonce: string; serial: string; connection_id: string;
  label?: string; hostname?: string; last_dev?: string; last_path?: string; last_seen?: number;
}
interface Proof {nonce: string; serial: string; reason: string}
interface Options {
  current(): View | null;
  currentConnection(view: View, connectionId?: string): boolean;
  board(key: string): Board | undefined;
  run(view: View, association: Proof | undefined, loginOS: string | undefined, progress: (phase: string) => void): Promise<Receipt | null>;
  adopt(view: View, key: string, serial?: string): void;
  showInfo(receipt: Receipt): void;
  refreshDevices(): void;
  openBlockingTask?(id: string): void;
}
interface Selection {view: View; connectionId?: string}
interface IdentifyRequest extends Selection {expectedSerial?: string; promotedSerial?: string}
interface Prompt extends Selection {offer: Offer; port: string; verified: boolean; reason: string}
interface Actions {
  cancel(prompt: Prompt): void;
  confirm(prompt: Prompt): void;
  verify(prompt: Prompt, value: boolean): void;
  explain(prompt: Prompt, value: string): void;
}
type Input = import('preact').TargetedEvent<HTMLInputElement>;
const {h, Fragment, render} = window.preact;
const ui = window.DeckLabUI;

function detail(label: string, id: string, text: string) {
  return h('div', null, h('dt', null, label), h('dd', {id, 'data-i18n-ignore':''}, text));
}
function ready(prompt: Prompt) {
  return prompt.verified && !!prompt.reason.trim();
}
function AssociationForm({prompt, actions}: {prompt: Prompt; actions: Actions}) {
  const {offer} = prompt, name = offer.label || offer.serial;
  const lastSeen = offer.last_seen ? new Date(offer.last_seen * 1000).toLocaleString() : '—';
  return h(Fragment, null,
    h('div', {class:'agent-share-head'}, h('strong', {id:'ia-title'}, '关联已有设备档案'),
      h('button', {id:'ia-close', type:'button', 'aria-label':'关闭', onClick:() => actions.cancel(prompt)}, '关闭')),
    h('p', {id:'ia-intro'}, '当前编号曾发生冲突。请核实此连接对应的开发板与已有档案属于同一块硬件。'),
    h('dl', {class:'ia-details'}, detail('当前串口', 'ia-port', prompt.port),
      detail('已有档案', 'ia-board', name + (offer.hostname && offer.hostname !== name ? ' · ' + offer.hostname : '')),
      detail('板卡序列号', 'ia-serial', offer.serial),
      detail('最近连接', 'ia-last', lastSeen + ' · ' + (offer.last_dev || offer.last_path || '—'))),
    h('p', {id:'ia-warning'}, '确认后将重新读取板载编号，保留原标签，并把本次连接的日志关联到该档案。仍有其他在线串口报告相同编号时会拒绝关联。'),
    h('label', {class:'ia-check'}, h('input', {id:'ia-verified', type:'checkbox', checked:prompt.verified,
      onChange:(event: Input) => actions.verify(prompt, event.currentTarget.checked)}),
      '我已核实旧日志属于此板，其他重复板已使用独立编号'),
    h('label', {class:'ft-field'}, '核实说明', h('input', {id:'ia-reason', type:'text', maxLength:600, autoComplete:'off',
      placeholder:'填写如何确认板卡与档案归属', value:prompt.reason,
      onInput:(event: Input) => actions.explain(prompt, event.currentTarget.value)})),
    h('p', {id:'ia-status', role:'status'}),
    h('div', {class:'ft-actions'},
      h('button', {id:'ia-cancel', type:'button', onClick:() => actions.cancel(prompt)}, '取消'),
      h('button', {id:'ia-confirm', class:'pri', type:'button', disabled:!ready(prompt),
        onClick:() => actions.confirm(prompt)}, '确认关联并重新识别')));
}
function create(options: Options) {
  const dialog = ui.byId('identity-association-dialog') as HTMLDialogElement;
  const {showTerminalStatus} = ui;
  let active: Prompt | null = null;
  let request: IdentifyRequest | null = null;

  function clearPrompt() {
    active = null;
    render(null, dialog);
  }
  function closePrompt() {
    clearPrompt();
    if (dialog.open) dialog.close();
  }
  function close() {
    request = null;
    if (active || dialog.open) closePrompt();
  }
  function current(prompt: Prompt) {
    return active === prompt && options.currentConnection(prompt.view, prompt.connectionId)
      && !options.board(prompt.view.key)?.serial;
  }
  function draw(prompt: Prompt) {
    render(h(AssociationForm, {prompt, actions}), dialog);
  }
  function open(selection: Selection, offer?: Offer) {
    const board = options.board(selection.view.key);
    if (!board || board.serial || typeof offer?.nonce !== 'string' || !offer.nonce
        || typeof offer.serial !== 'string' || !offer.serial || !offer.connection_id
        || offer.connection_id !== selection.connectionId) return false;
    const prompt: Prompt = {...selection, offer, port:board.dev || board.by_path || selection.view.key,
      verified:false, reason:''};
    active = prompt;
    draw(prompt);
    dialog.showModal();
    ui.byId('ia-cancel').focus();
    showTerminalStatus(' 请核实后确认关联已有档案');
    return true;
  }

  async function identify(view: View | null, proof?: Proof, loginOS?: string) {
    if (!view || !options.currentConnection(view, view.connectionId) || request || active) return;
    const selection: IdentifyRequest = {view, connectionId:view.connectionId, expectedSerial:proof?.serial};
    request = selection;
    const live = () => request === selection && options.currentConnection(selection.view, selection.connectionId);
    const label = proof ? '确认关联并重新识别' : '识别设备';
    showTerminalStatus(' ' + label + ' · 正在提交串口识别任务…');
    try {
      const receipt = await options.run(view, proof, loginOS, phase => {
        if (phase && live()) showTerminalStatus(' ' + label + ' · ' + phase);
      });
      if (!live()) return;
      if (selection.promotedSerial && (receipt?.serial !== selection.promotedSerial || receipt.device_key !== selection.view.key)) return;
      if (!receipt?.ok) { showTerminalStatus(' 失败：' + (receipt?.error || '')); return; }
      if (receipt.serial !== undefined || receipt.ips !== undefined) {
        if (receipt.device_key) options.adopt(selection.view, receipt.device_key, receipt.serial);
        options.showInfo(receipt);
        if (receipt.identified === false) {
          showTerminalStatus(' 探测完成；尚未绑定设备身份，终端和 AI 共享可继续使用');
        } else {
          const currentNotice = showTerminalStatus(' 识别完成');
          window.setTimeout(() => { if (currentNotice()) showTerminalStatus(''); }, 3000);
        }
      } else {
        showTerminalStatus(' 完成：ssh d=' + (receipt.sshd || '?'));
      }
      options.refreshDevices();
    } catch (error) {
      if (!live() || selection.promotedSerial) return;
      // Only an initial identify failure can offer recovery. A rejected/lost
      // confirmation must never reopen or silently replay its one-use nonce.
      const failure = error as {message?: string; result?: {code?: string; identity_confirmation?: Offer; blocking_task_id?: string}} | null;
      if (!proof && failure?.result?.code === 'identity-confirmation-required'
          && open(selection, failure.result.identity_confirmation)) return;
      const blocker = failure?.result?.blocking_task_id, openTask = options.openBlockingTask;
      if (blocker && /^[a-f0-9]{24}$/.test(blocker) && openTask) {
        showTerminalStatus(h('span', null, '原任务仍占用板卡或 USB。', ' ',
          h('button', {type:'button', onClick:() => openTask(blocker)}, '查看占用任务')));
        return;
      }
      showTerminalStatus(' 请求失败：' + (failure?.message || String(error)));
    } finally {
      if (request === selection) request = null;
    }
  }

  const actions: Actions = {
    cancel(prompt) {
      if (active !== prompt) return;
      if (current(prompt)) showTerminalStatus(' 已取消关联，设备保持待识别');
      closePrompt();
    },
    confirm(prompt) {
      if (!current(prompt) || !ready(prompt)) return;
      const proof = {nonce:prompt.offer.nonce, serial:prompt.offer.serial, reason:prompt.reason.trim()};
      closePrompt();
      void identify(prompt.view, proof);
    },
    verify(prompt, value) {
      if (!current(prompt)) return;
      prompt.verified = value;
      draw(prompt);
    },
    explain(prompt, value) {
      if (!current(prompt)) return;
      prompt.reason = value;
      draw(prompt);
    },
  };
  dialog.addEventListener('cancel', () => { if (active) actions.cancel(active); });
  dialog.addEventListener('close', () => { if (!dialog.open) clearPrompt(); });
  function followArchive(view: View | null, board: Board) {
    if (!view) return;
    const submitted = request;
    const samePort = submitted?.view === view && !view.serial && board.alive && board.serial
      && submitted.connectionId && submitted.connectionId === board.connection_id
      && (!submitted.expectedSerial || submitted.expectedSerial === board.serial);
    options.adopt(view, board.key, board.serial);
    // Polling can promote a pending port before its identification task returns.
    // Carry only that task into the new view. Manual navigation still drops it.
    const selected = options.current();
    if (submitted && samePort && !request && selected?.key === board.key
        && options.currentConnection(selected, submitted.connectionId)) {
      submitted.view = selected;
      submitted.promotedSerial = board.serial;
      request = submitted;
    }
  }
  return {close, followArchive, identifyCurrent(loginOS?: string) { void identify(options.current(), undefined, loginOS); }, check() {
    if (active && !current(active)) closePrompt();
    if (request && !options.currentConnection(request.view, request.connectionId)) request = null;
  }};
}

export const identityAssociation = {create};
