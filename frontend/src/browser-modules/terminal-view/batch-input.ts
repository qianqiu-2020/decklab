import type {Board} from '../device-directory/model';
import type {View} from './model';
import {createSessionClient} from './session-client';
import {errorMessage} from '../tasks/client';

type Kind = 'serial' | 'adb' | 'ssh';
type PickEvent = import('preact').TargetedEvent<HTMLSelectElement>;
interface Options {
  directory: {visible(): Board[]; find(key: string): Board | undefined; degraded(): boolean};
  ownsInput(owner?: TerminalInputLease | null): boolean;
  terminal: {readonly current: View | null; draft(): string; clearDraft(): void};
  directoryButton: HTMLElement;
  terminalButton: HTMLElement;
  dialog: HTMLDialogElement;
  fetch: typeof window.fetch;
}
interface Session {
  sid: string; kind: string; alive: boolean; title?: string;
  terminal_state?: {controller?: TerminalInputLease | null};
}
interface Row {
  key: string; connectionId: string; serial: string; dev: string; name: string;
  managed: boolean;
  sid: string; sessions?: Session[]; selected: boolean;
  unavailable?: string;
  result?: '已发送' | '已跳过' | '发送失败' | '结果未知';
  detail?: string;
  sending?: boolean;
}

async function pooled(rows: Row[], action: (row: Row) => Promise<void>) {
  let cursor = 0;
  async function worker() {
    while (cursor < rows.length) await action(rows[cursor++]);
  }
  await Promise.all(Array.from({length:Math.min(4, rows.length)}, worker));
}

// Fan out a single input line, never keyboard events. No reconnect, session
// takeover, or retry of an input whose delivery could be ambiguous.
export function mountBatchInput(options: Options) {
  const {directory, dialog, terminal, directoryButton, terminalButton, fetch, ownsInput} = options;
  const {h, render, Fragment} = window.preact;
  const t = window.DeckLabI18n?.translate || ((text: string) => text);
  const raw = {'data-i18n-ignore':''};
  const client = createSessionClient(fetch);
  let authorized = false, phase: 'choose' | 'review' | 'running' | 'done' = 'choose';
  let kind: Kind = 'serial', rows: Row[] = [], command = '', stopped = false;
  let origin: View | null = null;
  let generation = 0;
  const label = (channel: Kind) => channel === 'serial' ? t('串口') : channel.toUpperCase();
  const validLine = () => !!command.trim() && !/[\x00-\x1f\x7f]/.test(command) && new TextEncoder().encode(command).length < 32768;

  function blocked(row: Row): string {
    const board = directory.find(row.key);
    if (!authorized || directory.degraded() || board?.registry_degraded) return '暂时无法写入';
    if (!board?.alive || board.controller || board.connection_id !== row.connectionId || (board.serial || '') !== row.serial ||
        board.dev !== row.dev) return '串口连接已变化';
    if (board.busy || board.capture_paused || board.input_owner && !ownsInput(board.input_owner)) return '串口已占用或暂停采集';
    const view = terminal.current;
    if (view?.connectionId === row.connectionId && view.sid === row.sid &&
        (view.readonly || view.inputSending || view.inputQueue.length || view.serialStartupPending || view.serialSizePending)) return '当前终端只读或正在发送';
    return row.unavailable || (!row.sid ? '请选择会话' : '');
  }

  async function loadSessions(row: Row, version: number) {
    if (version !== generation) return;
    const query = new URLSearchParams({key:row.key, serial:row.serial, connection_id:row.connectionId});
    const controller = new AbortController(), timeout = window.setTimeout(() => controller.abort(), 8000);
    try {
      const reply = await fetch('/api/sessions?' + query, {cache:'no-store', signal:controller.signal});
      const result: {key?: string; sessions?: Session[]} = await reply.json();
      if (version !== generation) return;
      if (!reply.ok || result.key && result.key !== row.key || !Array.isArray(result.sessions)) throw new Error();
      const sessions = result.sessions.filter(s => s.kind === kind && s.sid && s.alive && ownsInput(s.terminal_state?.controller));
      row.sessions = sessions;
      row.unavailable = sessions.length ? '' : '没有当前网页控制的会话';
      const match = sessions.find(s => row.connectionId === origin?.connectionId && origin.sid === s.sid);
      row.sid = match?.sid || (sessions.length === 1 ? sessions[0].sid : '');
    } catch {
      row.unavailable = '无法读取会话';
    } finally {
      window.clearTimeout(timeout);
    }
    if (version === generation) draw();
  }

  function choose(channel: Kind) {
    if (phase === 'running' || !authorized) return;
    const version = ++generation;
    kind = channel;
    phase = 'choose';
    rows = [];
    const seen = new Set<string>();
    for (const board of directory.visible()) {
      const {key, connection_id, serial, dev} = board;
      if (!key || !board.alive || !dev || !connection_id || board.controller || seen.has(connection_id)) continue;
      seen.add(connection_id);
      if (kind !== 'serial' && !serial) continue;
      rows.push({key, connectionId:connection_id, dev, serial:serial || '', sid:kind === 'serial' ? 'serial' : '',
        managed:board.management_mode === 'port',
        name:board.port_alias || board.attachment_label || (serial || board.management_mode === 'port' ? board.label : '') || dev,
        selected:false, unavailable:kind === 'serial' ? '' : '正在读取会话'});
    }
    draw();
    if (kind !== 'serial') void pooled(rows, row => loadSessions(row, version));
  }

  function review() {
    if (!authorized || phase !== 'choose' || !validLine() || !rows.some(row => row.selected)) return;
    phase = 'review';
    draw();
  }

  async function send() {
    if (!authorized || phase !== 'review') return;
    const data = command + '\r';
    const size = new TextEncoder().encode(data).length;
    const version = ++generation;
    phase = 'running';
    stopped = false;
    rows = rows.filter(row => row.selected);
    const batch = rows;
    if (origin && terminal.current === origin && terminal.draft() === command) terminal.clearDraft();
    await pooled(batch, async row => {
      if (version !== generation) return;
      const reason = stopped ? '已停止排队' : blocked(row);
      if (reason) {
        row.result = '已跳过';
        row.detail = reason;
        draw();
        return;
      }
      row.sending = true;
      draw();
      const controller = new AbortController(), timeout = window.setTimeout(() => controller.abort(), 15000);
      try {
        const reply = await client.send(row, data, controller.signal);
        if (reply.ok && reply.written === size) row.result = '已发送';
        else {
          row.result = reply.outcome === 'unknown' || reply.ok !== false || (reply.written ?? 0) > 0 ? '结果未知' : '发送失败';
          row.detail = errorMessage(reply.error);
        }
      } catch {
        row.result = '结果未知';
      } finally {
        window.clearTimeout(timeout);
        row.sending = false;
        if (version === generation) draw();
      }
    });
    if (version !== generation) return;
    phase = 'done';
    draw();
  }

  function draw() {
    if (!authorized) return;
    const choosing = phase === 'choose', reviewing = phase === 'review', running = phase === 'running';
    const list = choosing ? rows : rows.filter(row => row.selected);
    const items = list.map(row => {
      const reason = choosing || reviewing ? blocked(row) : '';
      if (choosing && reason) row.selected = false;
      const status = row.result || (row.sending ? '正在发送' : reason);
      const detail = row.detail || (row.result === '结果未知' ? '请核对原终端，未自动重发' : '');
      return h('li', {key:row.connectionId},
        h('label', null,
          choosing && h('input', {type:'checkbox', checked:row.selected, disabled:!!reason,
            onChange:event => { if (phase === 'choose') row.selected = event.currentTarget.checked; draw(); }}),
          h('span', raw, h('strong', null, row.name), h('small', null,
            [row.name !== row.dev && row.dev, row.serial ? 'SN ' + row.serial : t(row.managed ? '接口模式' : '串口待识别')].filter(Boolean).join(' · ')))),
        h('div', null,
          choosing && row.sessions && row.sessions.length > 1
            ? h('select', {...raw, 'aria-label':row.name, value:row.sid, onChange:(event: PickEvent) => {
              row.sid = event.currentTarget.value; row.selected = false; draw();
            }}, h('option', {value:''}, t('请选择会话')), ...row.sessions.map(s =>
              h('option', {value:s.sid}, (s.title || kind.toUpperCase()) + ' · ' + s.sid.slice(-6))))
            : kind !== 'serial' && row.sid && h('small', raw, label(kind) + ' · ' + row.sid.slice(-6)),
          h('span', {class:'serial-identify-status', 'data-tone':row.result === '已发送' ? 'ok' : row.result ? 'error' : ''},
            t(status), detail && h('small', raw, t(detail)))));
    });
    const count = rows.filter(row => row.selected).length;
    const valid = validLine();
    const progress = list.filter(row => row.result).length, sent = list.filter(row => row.result === '已发送').length;
    render(h(Fragment, null,
      h('header', {class:'board-tests-head'},
        h('div', null, h('h2', {id:'batch-input-title'}, t(reviewing ? '核对批量发送' : '批量发送')),
          h('small', null, t('每台终端发送一行并回车。已发送仅表示输入已写入，请在各终端核对执行结果。'))),
        h('button', {type:'button', disabled:running, onClick:() => dialog.close()}, t('关闭'))),
      h('div', {class:'board-tests-body'},
        choosing ? h('div', {class:'batch-input-command'},
          h('select', {'aria-label':t('终端类型'), value:kind, onChange:(event: PickEvent) => choose(event.currentTarget.value as Kind)},
            ...(['serial','ssh','adb'] as const).map(k => h('option', {value:k}, label(k)))),
          h('input', {id:'batch-command', type:'text', value:command, autoComplete:'off', spellcheck:false,
            placeholder:t('输入一行命令'), 'aria-label':t('输入一行命令'), onInput:event => {
              if (phase === 'choose') command = event.currentTarget.value;
              draw();
            }}))
          : h('div', {class:'batch-input-command'}, h('strong', null, label(kind)), h('code', raw, command)),
        choosing && command && !valid && h('small', {role:'alert'}, t('请输入一行有效命令，不超过 32767 字节')),
        choosing && h('div', {class:'serial-identify-actions'},
          h('button', {type:'button', disabled:!rows.some(row => !blocked(row)), onClick:() => {
            rows.forEach(row => { row.selected = !blocked(row); }); draw();
          }}, t('选择当前列表可用终端')),
          h('button', {type:'button', disabled:!count, onClick:() => { rows.forEach(row => { row.selected = false; }); draw(); }}, t('清空选择')),
          h('button', {type:'button', onClick:() => choose(kind)}, t('刷新'))),
        items.length ? h('ul', null, items) : h('p', null, t('当前筛选范围内没有可选终端。'))),
      h('footer', {class:'serial-identify-actions'},
        h('span', {role:'status'}, choosing || reviewing ? t('已选择') + ' ' + count : t('已发送') + ' ' + sent + ' / ' + list.length,
          running && ' · ' + t('已结束') + ' ' + progress),
        choosing ? h('button', {type:'button', class:'pri', disabled:!valid || !count, onClick:review}, t('核对发送'))
          : reviewing ? h('div', {class:'serial-identify-actions'},
            h('button', {type:'button', onClick:() => { phase = 'choose'; draw(); }}, t('返回修改')),
            h('button', {type:'button', class:'pri', onClick:send}, t('确认发送')))
          : running ? h('button', {type:'button', disabled:stopped || !list.some(row => !row.result && !row.sending),
            onClick:() => { stopped = true; draw(); }}, t('停止排队'))
          : h('button', {type:'button', onClick:() => { command = ''; choose(kind); }}, t('重新选择')))), dialog);
  }

  function open(fromTerminal: boolean) {
    if (!authorized || dialog.open || phase === 'running') return;
    origin = fromTerminal ? terminal.current : null;
    command = origin ? terminal.draft() : '';
    choose(origin?.kind === 'ssh' || origin?.kind === 'adb' ? origin.kind : 'serial');
    dialog.showModal();
  }
  directoryButton.addEventListener('click', () => open(false));
  terminalButton.addEventListener('click', () => open(true));
  dialog.addEventListener('cancel', event => { if (phase === 'running') event.preventDefault(); });
  function reset() {
    generation++;
    rows = [];
    origin = null;
    command = '';
    phase = 'choose';
    render(null, dialog);
  }
  dialog.addEventListener('close', () => { if (!dialog.open) reset(); });
  window.addEventListener('decklab-language-change', () => { if (dialog.open) draw(); });
  return {
    authorize(value: boolean) {
      authorized = value;
      directoryButton.hidden = terminalButton.hidden = !authorized;
      if (!value) {
        if (dialog.open) dialog.close();
        reset();
      }
    },
    refresh() { if (dialog.open && phase !== 'running' && phase !== 'done') draw(); },
  };
}
