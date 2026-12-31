import {errorMessage} from '../tasks/client';

const {h, render, Fragment} = window.preact;
const translate = (text: string) => window.DeckLabI18n?.translate(text) ?? text;

type Owner = TerminalInputLease;
interface View {
  key: string; serial?: string; sid: string; connectionId?: string; readonly: boolean;
  registryDegraded?: boolean;
  kind?: CommandChannel | 'log';
  channelOwners?: ChannelOwners;
  canTakeover?: boolean;
  inputOwner?: Owner | null; ownerPending?: boolean | 'stale';
}
interface Receipt {
  ok?: boolean; error?: string; input_owner?: Owner | null; channel?: CommandChannel;
  blocking_task_id?: string;
}
interface Options {
  current(): View | null;
  isCurrent(view: View | null): view is View;
  canRecover(): boolean;
  controllerName(owner: Owner): string;
  owns(owner: Owner | null | undefined): boolean;
  advance(): void;
  update(view: View, owner: Owner | null): void;
}
interface InputView extends View {
  readonly: boolean;
  inputOwnerRevision?: number;
  inputQueue: unknown[];
  inputTimer: number;
  term?: {options: {cursorBlink?: boolean}};
}
interface InputModeOptions {
  isCurrent(view: InputView): boolean;
  owns(owner: Owner | null | undefined): boolean;
  display(view: InputView): void;
  composer(view: InputView): void;
  sessionControls(view: InputView): void;
  inputControls(view: InputView): void;
  advance(): void;
  rememberOwner(view: InputView, owner: Owner | null): void;
}

function createMode(options: InputModeOptions) {
  const {showTerminalStatus} = window.DeckLabUI;
  const {owns} = options;

  function renderMode(view: InputView) {
    if (!options.isCurrent(view)) return;
    view.inputOwnerRevision ??= 0;
    options.display(view);
    options.composer(view);
    options.sessionControls(view);
    options.inputControls(view);
  }

  function apply(view: InputView, owner: Owner | null) {
    const previous = view.inputOwner;
    view.inputOwner = owner;
    if (view.sid !== 'serial') {
      // Independent command sessions do not change this PTY's controller.
      if ((view.kind === 'adb' || view.kind === 'ssh') && view.registryDegraded) {
        view.readonly = true;
        view.canTakeover = false;
        view.inputQueue = [];
        clearTimeout(view.inputTimer);
        view.inputTimer = 0;
        if (view.term) view.term.options.cursorBlink = false;
        renderMode(view);
      }
      return;
    }
    const changed = previous?.id !== owner?.id || previous?.generation !== owner?.generation || previous?.state !== owner?.state;
    if (changed || previous?.scope !== owner?.scope || previous?.actor !== owner?.actor || previous?.client_id !== owner?.client_id) {
      view.inputOwnerRevision = (view.inputOwnerRevision ?? 0) + 1;
    }
    view.readonly = !!view.registryDegraded || !!owner && !owns(owner);
    if (view.readonly) {
      view.inputQueue = [];
      clearTimeout(view.inputTimer);
      view.inputTimer = 0;
    }
    if (view.term) view.term.options.cursorBlink = !view.readonly;
    renderMode(view);
    if (changed && !view.registryDegraded) {
      showTerminalStatus(!owner ? '已恢复共享串口输入'
        : owner.scope === 'channel' ? '串口已预约执行命令，仍可查看输出'
        : owner.scope === 'board' ? owns(owner) ? '当前页面使用中心租约' : '开发板执行输入已占用；核对原操作后再恢复，输出仍可查看'
        : owns(owner) ? '当前页面已占用串口输入' : '另一客户端已占用串口输入；输出仍可查看');
    }
  }

  function fromInventory(view: InputView, owner?: Owner | null) {
    if (!options.isCurrent(view)) return;
    // Keep another claim blocked until the old operation settles, but trust fresh inventory.
    if (view.registryDegraded && view.ownerPending) view.ownerPending = 'stale';
    if (view.ownerPending !== true) apply(view, owner ?? null);
  }

  function fromReceipt(view: InputView, owner?: Owner | null) {
    if (!options.isCurrent(view) || view.registryDegraded) return;
    apply(view, owner ?? null);
    options.rememberOwner(view, owner ?? null);
  }

  function fromStream(view: InputView, owner?: Owner | null) {
    if (!options.isCurrent(view) || view.registryDegraded || view.ownerPending === true) return;
    options.advance();
    fromReceipt(view, owner);
  }

  return {render:renderMode, fromInventory, fromReceipt, fromStream};
}

type CheckboxChange = import('preact').TargetedEvent<HTMLInputElement>;
function KeyboardControl({active, readonly, change}: {
  active: boolean; readonly: boolean; change(value: boolean): void;
}) {
  return h('label', {class:'chk'},
    h('input', {id:'d-kbd', type:'checkbox', checked:active, disabled:readonly,
      onChange:(event: CheckboxChange) => change(event.currentTarget.checked)}), ' 键盘直通');
}

interface ActionProps {
  serial: boolean;
  readonly: boolean;
  rightPaste: boolean;
  slowPaste: boolean;
  lease: {label: string; title: string; disabled: boolean; unlock: boolean};
  channels: {id: string; kind: string; label: string; disabled: boolean; recover(): void}[];
  paste(): void;
  changeRightPaste(value: boolean): void;
  changeSlowPaste(value: boolean): void;
  changeOwner(): void;
}
function InputActions({serial, readonly, rightPaste, slowPaste, lease, channels, paste,
    changeRightPaste, changeSlowPaste, changeOwner}: ActionProps) {
  const summary = ['ADB', 'SSH'].flatMap(kind => {
    const count = channels.filter(c => c.kind === kind).length;
    return count ? [count === 1 ? kind : kind + ' × ' + count] : [];
  });
  return h(Fragment, null,
    h('button', {id:'b-paste', type:'button', title:'粘贴剪贴板内容到会话', disabled:readonly, onClick:paste},
      h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-clipboard-text'})), '粘贴'),
    h('button', {id:'b-input-owner', type:'button', hidden:!serial,
      disabled:lease.disabled, title:lease.title, onClick:changeOwner},
      h('svg', {class:'icon', 'aria-hidden':'true'},
        h('use', {id:'input-owner-icon', href:'/static/icons.svg#i-' + (lease.unlock ? 'lock-open' : 'lock')})),
      h('span', {id:'input-owner-label'}, lease.label)),
    h('button', {id:'input-options-trigger', class:'menu-trigger', type:'button', hidden:!serial,
      popovertarget:'input-options-menu', 'aria-controls':'input-options-menu'}, '输入选项',
      summary.length ? ' · ' + summary.join(' / ') : null),
    h('div', {id:'input-options-menu', class:'action-menu', popover:'auto', 'aria-label':'输入选项'},
      channels.map(c => h('button', {key:c.id, id:'recover-channel-' + c.id, type:'button',
        disabled:c.disabled, onClick:c.recover}, c.label)),
      channels.length ? h('hr', null) : null,
      h('label', {class:'chk'},
        h('input', {id:'d-right-paste', type:'checkbox', checked:rightPaste,
          onChange:(event: CheckboxChange) => changeRightPaste(event.currentTarget.checked)}), ' 右键粘贴'),
      h('label', {id:'slow-paste-option', class:'chk', hidden:!serial,
        title:'GRUB/固件接管串口输入后若批量粘贴丢字，可逐字符发送'},
        h('input', {id:'d-slow-paste', type:'checkbox', checked:slowPaste, disabled:readonly,
          onChange:(event: CheckboxChange) => changeSlowPaste(event.currentTarget.checked)}), ' 固件慢速粘贴')));
}

function create(options: Options) {
  const {byId: $, fetch, showTerminalStatus: notice} = window.DeckLabUI;
  const keyboard = $('terminal-keyboard-control'), actions = $('terminal-input-actions');
  const storageKey = 'decklab-terminal-right-paste';
  let keyboardEnabled = true, rightPaste = true, slowPaste = false;
  let shown: View | null = null;
  let requestPaste: (() => void) | undefined;
  try { rightPaste = window.localStorage.getItem(storageKey) !== '0'; } catch (_) { /* Keep the page default. */ }
  const post = (route: string, payload: object) => fetch('/api/' + route, {
    method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload),
  });

  function refresh(view: View) {
    if (shown !== view) closeOptions();
    shown = view;
    paint();
  }

  function closeOptions() {
    window.DeckLabUI.hideActionMenu?.($('input-options-menu'));
  }

  function changeRightPaste(value: boolean) {
    rightPaste = value;
    try { window.localStorage.setItem(storageKey, value ? '1' : '0'); } catch (_) { /* Keep the page setting. */ }
  }

  function paint() {
    const owner = shown?.inputOwner;
    const board = owner?.scope === 'board', scoped = owner?.scope === 'channel';
    const own = options.owns(owner);
    const allowed = options.canRecover();
    const label = scoped ? allowed ? '恢复串口预约' : '串口已预约'
      : board ? own ? '中心租约' : '恢复执行占用' : !owner ? '占用输入'
      : !own ? '接管输入' : owner.return_controller ? '交还原操作者' : '释放输入';
    const title = scoped ? translate('串口已预约执行命令，仍可查看输出') : board ? translate(own ? '在中心续租或释放板卡'
      : allowed ? '板级执行占用；核实原操作已停止后才能人工恢复'
      : '需要工位管理员或板卡维护者恢复执行占用；输出仍可查看')
      : owner ? translate('串口输入由 ' + options.controllerName(owner) + ' 占用；输出仍可共享查看')
        : translate('可选占用串口输入，其他人仍可查看输出');
    const readonly = shown?.readonly ?? true;
    const disabled = !!shown?.registryDegraded || !!shown?.ownerPending;
    const channels = (['adb', 'ssh'] as const).flatMap(channel => {
      const owners = shown?.channelOwners?.[channel];
      if (!Array.isArray(owners)) return [];
      const kind = channel.toUpperCase();
      return owners.flatMap(held => {
        if (held?.scope !== 'channel' || held.channel !== channel || !Number.isSafeInteger(held.generation)) return [];
        const label = [kind + ' #' + held.generation, held.session_name, options.controllerName(held),
          translate(held.state === 'recovery' ? '待恢复' : '活动占用')];
        if (allowed) label.push(translate('核实后恢复'));
        return [{id:channel + '-' + held.generation, kind, label:label.filter(Boolean).join(' · '), disabled:disabled || !allowed,
          recover:() => { closeOptions(); void changeOwner(held); }}];
      });
    });
    render(h(KeyboardControl, {active:keyboardEnabled, readonly, change:value => { keyboardEnabled = value; }}), keyboard);
    render(h(InputActions, {serial:shown?.sid === 'serial', readonly, rightPaste, slowPaste,
      channels, lease:{label:translate(label), title, disabled:disabled || ((board || scoped) && !allowed), unlock:board || scoped || own},
      paste:() => requestPaste?.(), changeRightPaste, changeSlowPaste:value => { slowPaste = value; },
      changeOwner:() => { void changeOwner(); }}), actions);
  }

  async function recover(view: View, serial: string, expected: Owner, current: () => boolean) {
    const channel = expected.scope === 'channel' ? expected.channel : undefined;
    if (expected.scope === 'channel' && (!channel || !['serial','adb','ssh'].includes(channel))) {
      throw new Error('执行占用回执无效；原占用仍保留');
    }
    const query = 'key=' + encodeURIComponent(view.key) + '&serial=' + encodeURIComponent(serial)
      + (channel ? '&scope=channel&channel=' + channel + '&generation=' + expected.generation : '');
    const response = await fetch('/api/input-owner?' + query, {cache:'no-store'});
    const result: Receipt = await response.json();
    if (!current()) return;
    if (!response.ok || !Object.prototype.hasOwnProperty.call(result, 'input_owner')) {
      throw new Error(errorMessage(result.error) || '无法核对当前执行占用；原占用仍保留');
    }
    const owner = result.input_owner;
    const changed = '执行占用已变化，请核对当前状态后再操作';
    if (owner?.scope !== expected.scope || !owner || channel && (result.channel !== channel
        || owner.channel !== channel || !expected.connection_id || owner.connection_id !== expected.connection_id)) {
      if (!channel) options.update(view, owner || null);
      notice(changed);
      return;
    }
    const generation = owner.generation;
    if (owner.serial !== serial || typeof owner.id !== 'string' || !owner.id || typeof owner.actor !== 'string'
        || typeof generation !== 'number' || !Number.isSafeInteger(generation) || generation < 1
        || (owner.state !== 'active' && owner.state !== 'recovery')) {
      throw new Error('执行占用回执无效；原占用仍保留');
    }
    if (!channel || channel === 'serial') options.update(view, owner);
    if (expected.id !== owner.id || expected.generation !== generation || expected.actor !== owner.actor ||
        expected.session_name !== owner.session_name) { notice(changed); return; }
    const confirmation = translate('仅在已独立确认原任务和外部执行进程停止后恢复。恢复不代表操作成功，也不会回滚板卡改动。是否确认已停止？')
      + (channel ? '\n' + serial + ' · ' + (channel === 'serial' ? translate('串口') : channel.toUpperCase()) : '')
      + (owner.session_name ? ' · ' + owner.session_name : '')
      + '\n' + translate('占用者：') + owner.actor + '\n' + translate('状态：')
      + translate(owner.state === 'recovery' ? '待恢复' : '活动占用') + '\n' + translate('占用代次：') + generation;
    if (!window.confirm(confirmation)) { notice('未确认原执行停止，执行占用仍保留'); return; }
    const reason = window.prompt(translate('填写已确认原执行停止的核查说明（必填）'), '')?.trim();
    if (!current()) return;
    if (!reason) { notice('未填写停止核查说明，执行占用仍保留'); return; }
    // After dispatch a lost reply cannot tell us whether the collector released it.
    let reply: Response, receipt: Receipt;
    try {
      reply = await post('input-release', {key:view.key, serial, actor:'web', scope:channel ? 'channel' : 'board', channel,
        expected_generation:generation, process_stopped_confirmed:true, reason});
      receipt = await reply.json();
    } catch {
      throw new Error('恢复尚未确认');
    }
    if (!current()) return;
    if (!reply.ok && reply.status >= 400 && reply.status < 500 && reply.status !== 408 && receipt?.ok === false) {
      const task = receipt.blocking_task_id;
      const detail = reply.status === 403 ? '需要工位管理员或板卡维护者恢复执行占用；当前占用仍保留'
        : (errorMessage(receipt.error) || '恢复尚未确认') + '；执行占用仍保留';
      notice(detail + (task && /^[a-f0-9]{24}$/.test(task) ? translate('（阻塞任务：') + task + '）' : ''));
      return;
    }
    if (!reply.ok || !receipt?.ok || receipt.input_owner !== null || receipt.channel !== channel) {
      throw new Error('恢复尚未确认');
    }
    options.advance();
    if (channel && view.channelOwners) {
      const peers = view.channelOwners[channel]?.filter(o => o.id !== owner.id);
      view.channelOwners = {...view.channelOwners, [channel]:peers};
    }
    if (!channel || channel === 'serial') options.update(view, null);
    notice('已人工恢复执行占用；原任务结果保持不变');
  }

  async function changeOwner(selected?: Owner) {
    const view = options.current();
    if (!options.isCurrent(view) || view.sid !== 'serial' || view.registryDegraded || view.ownerPending) return;
    if (selected && (!selected.channel || !view.channelOwners?.[selected.channel]?.includes(selected))) return;
    const {connectionId, serial} = view;
    const owner = selected || view.inputOwner;
    const boardOwner = owner?.scope === 'board' || owner?.scope === 'channel';
    if (boardOwner && (!options.canRecover() || !serial)) return;
    const current = () => options.isCurrent(view) && view.ownerPending === true && !view.registryDegraded
      && view.sid === 'serial' && view.serial === serial
      && (owner?.scope === 'board' || view.connectionId === connectionId);
    view.ownerPending = true;
    options.advance();
    refresh(view);
    try {
      if (boardOwner && serial) { await recover(view, serial, owner, current); return; }
      const release = options.owns(owner);
      const target = {key:view.key, serial, actor:'web', connection_id:connectionId || undefined};
      const response = await post(release ? 'input-release' : 'input-claim', release ? {...target, id:owner?.id}
        : {...target, takeover:!!owner, expected_owner:owner?.id});
      const receipt: Receipt = await response.json();
      if (!current()) return;
      if (!response.ok || !receipt.ok) { notice(errorMessage(receipt.error) || '输入占用操作失败'); return; }
      const next = receipt.input_owner || null;
      options.advance();
      options.update(view, next);
      notice(release ? (next ? '已交还串口输入 · ' + options.controllerName(next) : '已恢复共享串口输入')
        : '已占用串口输入；其他人仍可查看输出');
    } catch (error) {
      if (!current()) return;
      const detail = error instanceof Error ? error.message : String(error);
      notice(boardOwner ? detail + '；请先查询原操作，不重复恢复' : detail);
    } finally {
      view.ownerPending = false;
      if (options.isCurrent(view)) refresh(view);
    }
  }
  paint();
  return {refresh, closeOptions, slowPaste:() => slowPaste, rightPaste:() => rightPaste,
    keyboardEnabled:() => keyboardEnabled,
    resetSlowPaste:() => { if (slowPaste) { slowPaste = false; paint(); } },
    bindPaste: (action: () => void) => { requestPaste = action; }};
}

export {create, createMode};
