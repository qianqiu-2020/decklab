/* Serial input ownership uses the existing collector leases. */
const deckLabTerminalInputOwner = (function (browser: Window) {
  'use strict';
  const {h, render, Fragment} = browser.preact;
  const translate = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;

  type Owner = TerminalInputLease;
  interface View {
    key: string; serial?: string; sid: string; connectionId?: string; readonly: boolean;
    inputOwner?: Owner | null; ownerPending?: boolean;
  }
  interface Receipt {ok?: boolean; error?: string; input_owner?: Owner | null}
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
    display(view: InputView): void;
    composer(view: InputView): void;
    sessionControls(view: InputView): void;
    inputControls(view: InputView): void;
    advance(): void;
    rememberOwner(view: InputView, owner: Owner | null): void;
  }

  function owns(owner: Owner | null | undefined) {
    return owner?.scope !== 'board' && owner?.actor === 'web' && owner.client_id === browser.DeckLabUI.clientId;
  }

  function createMode(options: InputModeOptions) {
    const {showTerminalStatus} = browser.DeckLabUI;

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
      if (view.sid !== 'serial') return;
      const changed = previous?.id !== owner?.id || previous?.generation !== owner?.generation || previous?.state !== owner?.state;
      if (changed || previous?.scope !== owner?.scope || previous?.actor !== owner?.actor || previous?.client_id !== owner?.client_id) {
        view.inputOwnerRevision = (view.inputOwnerRevision ?? 0) + 1;
      }
      view.readonly = !!owner && !owns(owner);
      if (view.readonly) {
        view.inputQueue = [];
        clearTimeout(view.inputTimer);
        view.inputTimer = 0;
      }
      if (view.term) view.term.options.cursorBlink = !view.readonly;
      renderMode(view);
      if (changed) {
        showTerminalStatus(!owner ? '已恢复共享串口输入'
          : owner.scope === 'board' ? '开发板执行输入已占用；核对原操作后再恢复，输出仍可查看'
          : owns(owner) ? '当前页面已占用串口输入' : '另一客户端已占用串口输入；输出仍可查看');
      }
    }

    function fromInventory(view: InputView, owner?: Owner | null) {
      if (options.isCurrent(view) && !view.ownerPending) apply(view, owner ?? null);
    }

    function fromReceipt(view: InputView, owner?: Owner | null) {
      if (!options.isCurrent(view)) return;
      apply(view, owner ?? null);
      options.rememberOwner(view, owner ?? null);
    }

    function fromStream(view: InputView, owner?: Owner | null) {
      if (!options.isCurrent(view) || view.ownerPending) return;
      options.advance();
      fromReceipt(view, owner);
    }

    return {render:renderMode, fromInventory, fromReceipt, fromStream};
  }

  function toolbarSlot(id: string, legacyNodes: () => HTMLElement[]) {
    const existing = browser.DeckLabUI.byId(id);
    if (existing) return existing;
    const legacy = legacyNodes();
    const slot = browser.document.createElement('span');
    slot.id = id;
    slot.style.display = 'contents';
    legacy[0].before(slot);
    legacy.forEach(control => control.remove());
    return slot;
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
    paste(): void;
    changeRightPaste(value: boolean): void;
    changeSlowPaste(value: boolean): void;
    changeOwner(): void;
  }
  function InputActions({serial, readonly, rightPaste, slowPaste, lease, paste,
      changeRightPaste, changeSlowPaste, changeOwner}: ActionProps) {
    return h(Fragment, null,
      h('button', {id:'b-paste', type:'button', title:'粘贴剪贴板内容到会话', disabled:readonly, onClick:paste},
        h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-clipboard-text'})), '粘贴'),
      h('button', {id:'b-input-owner', type:'button', hidden:!serial,
        disabled:lease.disabled, title:lease.title, onClick:changeOwner},
        h('svg', {class:'icon', 'aria-hidden':'true'},
          h('use', {id:'input-owner-icon', href:'/static/icons.svg#i-' + (lease.unlock ? 'lock-open' : 'lock')})),
        h('span', {id:'input-owner-label'}, lease.label)),
      h('button', {id:'input-options-trigger', class:'menu-trigger', type:'button', hidden:!serial,
        popovertarget:'input-options-menu', 'aria-controls':'input-options-menu'}, '输入选项'),
      h('div', {id:'input-options-menu', class:'action-menu', popover:'auto', 'aria-label':'输入选项'},
        h('label', {class:'chk'},
          h('input', {id:'d-right-paste', type:'checkbox', checked:rightPaste,
            onChange:(event: CheckboxChange) => changeRightPaste(event.currentTarget.checked)}), ' 右键粘贴'),
        h('label', {id:'slow-paste-option', class:'chk', hidden:!serial,
          title:'GRUB/固件接管串口输入后若批量粘贴丢字，可逐字符发送'},
          h('input', {id:'d-slow-paste', type:'checkbox', checked:slowPaste, disabled:readonly,
            onChange:(event: CheckboxChange) => changeSlowPaste(event.currentTarget.checked)}), ' 固件慢速粘贴')));
  }

  function create(options: Options) {
    const {byId: $, fetch, showTerminalStatus: notice} = browser.DeckLabUI;
    const keyboard = toolbarSlot('terminal-keyboard-control', () => [$('d-kbd').parentElement!]);
    const actions = toolbarSlot('terminal-input-actions', () =>
      ['b-paste', 'b-input-owner', 'input-options-trigger', 'input-options-menu'].map($));
    const storageKey = 'decklab-terminal-right-paste';
    let keyboardEnabled = true, rightPaste = true, slowPaste = false;
    let shown: View | null = null;
    let requestPaste: (() => void) | undefined;
    try { rightPaste = browser.localStorage.getItem(storageKey) !== '0'; } catch (_) { /* Keep the page default. */ }
    const post = (route: string, payload: object) => fetch('/api/' + route, {
      method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload),
    });

    function refresh(view: View) {
      if (shown !== view) closeOptions();
      shown = view;
      paint();
    }

    function closeOptions() {
      $('input-options-menu')?.hidePopover?.();
    }

    function changeRightPaste(value: boolean) {
      rightPaste = value;
      try { browser.localStorage.setItem(storageKey, value ? '1' : '0'); } catch (_) { /* Keep the page setting. */ }
    }

    function paint() {
      const owner = shown?.inputOwner;
      const board = owner?.scope === 'board';
      const own = options.owns(owner);
      const allowed = options.canRecover();
      const label = board ? '恢复执行占用' : !owner ? '占用输入'
        : !own ? '接管输入' : owner.return_controller ? '交还原操作者' : '释放输入';
      const title = board ? translate(allowed ? '板级执行占用；核实原操作已停止后才能人工恢复'
        : '需要主访问身份恢复执行占用；输出仍可查看')
        : owner ? translate('串口输入由 ' + options.controllerName(owner) + ' 占用；输出仍可共享查看')
          : translate('可选占用串口输入，其他人仍可查看输出');
      const readonly = shown?.readonly ?? true;
      render(h(KeyboardControl, {active:keyboardEnabled, readonly, change:value => { keyboardEnabled = value; }}), keyboard);
      render(h(InputActions, {serial:shown?.sid === 'serial', readonly, rightPaste, slowPaste,
        lease:{label:translate(label), title, disabled:!!shown?.ownerPending || (board && !allowed), unlock:board || own},
        paste:() => requestPaste?.(), changeRightPaste, changeSlowPaste:value => { slowPaste = value; },
        changeOwner:() => { void changeOwner(); }}), actions);
    }

    async function recover(view: View, serial: string, expected: Owner, current: () => boolean) {
      const query = 'key=' + encodeURIComponent(view.key) + '&serial=' + encodeURIComponent(serial);
      const response = await fetch('/api/input-owner?' + query, {cache:'no-store'});
      const result: Receipt = await response.json();
      if (!current()) return;
      if (!response.ok || !Object.prototype.hasOwnProperty.call(result, 'input_owner')) {
        throw new Error(result.error || '无法核对当前执行占用；原占用仍保留');
      }
      const owner = result.input_owner;
      const changed = '执行占用已变化，请核对当前状态后再操作';
      if (owner?.scope !== 'board') {
        options.update(view, owner || null);
        notice(changed);
        return;
      }
      const generation = owner.generation;
      if (owner.serial !== serial || typeof owner.id !== 'string' || !owner.id || typeof owner.actor !== 'string'
          || typeof generation !== 'number' || !Number.isSafeInteger(generation) || generation < 1
          || (owner.state !== 'active' && owner.state !== 'recovery')) {
        throw new Error('执行占用回执无效；原占用仍保留');
      }
      options.update(view, owner);
      if (expected.id !== owner.id || expected.generation !== generation) { notice(changed); return; }
      const confirmation = translate('仅在已独立确认原任务和外部执行进程停止后恢复。恢复不代表操作成功，也不会回滚板卡改动。是否确认已停止？')
        + '\n' + translate('占用者：') + owner.actor + '\n' + translate('状态：')
        + translate(owner.state === 'recovery' ? '待恢复' : '活动占用') + '\n' + translate('占用代次：') + generation;
      if (!browser.confirm(confirmation)) { notice('未确认原执行停止，执行占用仍保留'); return; }
      const reason = browser.prompt(translate('填写已确认原执行停止的核查说明（必填）'), '')?.trim();
      if (!current()) return;
      if (!reason) { notice('未填写停止核查说明，执行占用仍保留'); return; }
      const reply = await post('input-release', {key:view.key, serial, actor:'web', scope:'board',
        expected_generation:generation, process_stopped_confirmed:true, reason});
      const receipt: Receipt = await reply.json();
      if (!current()) return;
      if (!reply.ok || !receipt.ok || receipt.input_owner !== null) {
        const detail = reply.status === 403 ? '需要主访问身份恢复执行占用；当前占用仍保留'
          : (receipt.error || '恢复尚未确认') + '；执行占用仍保留';
        throw new Error(detail);
      }
      options.advance();
      options.update(view, null);
      notice('已人工恢复执行占用；原任务结果保持不变');
    }

    async function changeOwner() {
      const view = options.current();
      if (!options.isCurrent(view) || view.sid !== 'serial' || view.ownerPending) return;
      const {inputOwner:owner, connectionId, serial} = view;
      const boardOwner = owner?.scope === 'board';
      if (boardOwner && (!options.canRecover() || !serial)) return;
      const current = () => options.isCurrent(view) && view.sid === 'serial' && view.serial === serial
        && (boardOwner || view.connectionId === connectionId);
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
        if (!response.ok || !receipt.ok) { notice(receipt.error || '输入占用操作失败'); return; }
        const next = receipt.input_owner || null;
        options.advance();
        options.update(view, next);
        notice(release ? (next ? '已交还串口输入 · ' + options.controllerName(next) : '已恢复共享串口输入')
          : '已占用串口输入；其他人仍可查看输出');
      } catch (error) {
        if (!current()) return;
        const detail = error instanceof Error ? error.message : String(error);
        notice(boardOwner ? detail + (detail.includes('占用仍保留') ? '' : '；执行占用仍保留')
          + '；请先查询原操作，不重复恢复' : detail);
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

  const registered = {create, createMode, owns};
  Object.assign(browser, {DeckLabTerminalInputOwner:registered});
  return registered;
})(window);
