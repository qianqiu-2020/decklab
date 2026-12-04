const deckLabBootCompare = (function (global: Window) {
  'use strict';

  type Side = 'left' | 'right';
  interface Board {key: string; serial: string; label?: string}
  interface Boot {id: string; number: number; started?: string; marker?: string}
  interface Inline {text: string; changed?: boolean}
  interface DiffRow {
    type: string;
    left_no?: number | null;
    right_no?: number | null;
    left?: string;
    right?: string;
    left_spans?: Inline[];
    right_spans?: Inline[];
  }
  interface Result {
    counts: {added: number; removed: number; changed: number};
    clues: {line: number; text: string}[];
    rows: DiffRow[];
    truncated?: boolean;
  }
  interface Picker {device: string; boot: string; options: Boot[]}

  const dialog = document.getElementById('boot-compare-dialog') as HTMLDialogElement | null;
  if (!dialog) return;
  const host = dialog;
  const {h, render, Fragment} = global.preact;
  const sides: Side[] = ['left', 'right'];
  const picker = (device = ''): Picker => ({device, boot:'', options:[]});
  const ready = '选择两次启动后比较。';
  let devices: Board[] = [];
  let picks = {left:picker(), right:picker()};
  const bootRequests = {left:0, right:0};
  let compareRequest = 0;
  let status = ready, comparing = false, result: Result | undefined;
  let mounted = false;

  function changed(event: Event) { return (event.currentTarget as HTMLSelectElement).value; }

  function BootPicker({side, value}: {side: Side; value: Picker}) {
    return h('div', null, h('h3', null, side === 'left' ? '基准启动' : '目标启动'),
      h('label', null, '设备', h('select', {id:'bc-' + side + '-device', value:value.device,
        onChange:(event: Event) => { selectDevice(side, changed(event)); }}, devices.map(board =>
          h('option', {key:board.key, value:board.key}, (board.label || board.key) + ' · ' + board.serial)))),
      h('label', null, '启动次数', h('select', {id:'bc-' + side + '-boot', value:value.boot,
        onChange:(event: Event) => { selectBoot(side, changed(event)); }}, value.options.map(boot =>
          h('option', {key:boot.id, value:boot.id}, '第 ' + boot.number + ' 次 · ' +
            (boot.started || '时间未知') + ' · ' + (boot.marker || '启动'))))));
  }

  function DiffCell({row, side}: {row: DiffRow; side: Side}) {
    const spans = row[`${side}_spans`];
    return h('div', {className:'bc-cell'},
      h('span', {className:'bc-line-no'}, row[`${side}_no`] || ''),
      h('span', {className:'bc-content'}, Array.isArray(spans) ? spans.map((part, index) => h('span', {key:index,
        className:part.changed ? side === 'left' ? 'bc-inline-remove' : 'bc-inline-add' : undefined}, part.text)) : row[side] || ''));
  }

  function Comparison({value}: {value?: Result}) {
    return h('div', {id:'bc-results', className:'bc-results', hidden:!value},
      h('div', {id:'bc-summary', className:'bc-summary'}, value && ('新增 ' + value.counts.added + ' 行 · 缺少 ' +
        value.counts.removed + ' 行 · 变化 ' + value.counts.changed + ' 行' + (value.truncated ? ' · 差异过多，仅显示前 1500 行' : ''))),
      h('div', {id:'bc-clues', className:'bc-clues'}, value ? [h('strong', {key:'heading'}, '目标启动新增的异常线索'),
        value.clues.length ? value.clues.map((clue, index) => h('div', {key:index}, h('span', null, '第 ' + clue.line + ' 行  '),
          h('span', {className:'bc-clue-text'}, clue.text))) : h('p', {key:'empty'}, '未发现新增的错误或超时关键词；请查看下方差异。')] : null),
      h('div', {className:'bc-diff-head'}, h('span', null, '基准日志'), h('span', null, '目标日志')),
      h('div', {id:'bc-diff', className:'bc-diff'}, value ? value.rows.length ? value.rows.map((row, index) =>
        h('div', {className:'bc-row bc-' + row.type, key:index}, h(DiffCell, {row, side:'left'}), h(DiffCell, {row, side:'right'})))
        : h('p', null, '归一化时间戳后，两次启动的日志内容一致。') : null));
  }

  function paint() {
    render(h(Fragment, null,
      h('div', {className:'bc-head'}, h('div', null, h('strong', {id:'bc-title'}, '启动日志对比'),
        h('small', null, '左侧基准 · 右侧异常或目标启动')),
        h('button', {id:'bc-close', type:'button', onClick:() => host.close()}, '关闭')),
      h('div', {className:'bc-pickers'}, sides.map(side => h(BootPicker, {key:side, side, value:picks[side]}))),
      h('div', {className:'bc-actions'}, h('span', {id:'bc-status', role:'status'}, status),
        h('button', {id:'bc-run', className:'pri', type:'button', disabled:comparing, onClick:() => { void compare(); }}, '比较差异')),
      h(Comparison, {value:result})), host);
  }

  async function request<T>(path: string, parameters: Record<string, string>, errorText: string): Promise<T> {
    const reply = await global.fetch(path + '?' + new URLSearchParams(parameters), {cache:'no-store'});
    const result = await reply.json() as T & {error?: string};
    if (!reply.ok) throw new Error(result.error || errorText);
    return result;
  }

  function resetComparison() {
    compareRequest++;
    comparing = false;
    result = undefined;
    status = ready;
  }

  function invalidateRequests() {
    sides.forEach(side => { bootRequests[side]++; });
    resetComparison();
  }

  async function fetchBoots(side: Side) {
    const sequence = ++bootRequests[side];
    const device = devices.find(board => board.key === picks[side].device);
    const current = () => host.open && sequence === bootRequests[side];
    if (!device) return;
    try {
      const {boots = []} = await request<{boots?: Boot[]}>('/api/logs', {key:device.key, serial:device.serial}, '读取归档失败');
      if (!current()) return;
      picks[side] = {device:device.key, options:boots, boot:boots[side === 'left' && boots.length > 1 ? 1 : 0]?.id || ''};
      if (!comparing) status = boots.length ? ready : '该设备暂无可识别的启动记录。';
    } catch (error) {
      if (!current()) return;
      status = error instanceof Error ? error.message : '读取归档失败';
    }
    paint();
  }

  function selectDevice(side: Side, key: string) {
    picks[side] = picker(key);
    resetComparison();
    paint();
    void fetchBoots(side);
  }

  function selectBoot(side: Side, id: string) {
    picks[side].boot = id;
    resetComparison();
    paint();
  }

  async function compare() {
    if (comparing) return;
    const left = devices.find(board => board.key === picks.left.device);
    const right = devices.find(board => board.key === picks.right.device);
    const leftId = picks.left.boot, rightId = picks.right.boot;
    if (!left || !right || !leftId || !rightId) {
      status = '请先选择两次启动。'; paint(); return;
    }
    if (left.serial === right.serial && leftId === rightId) {
      status = '请选择不同的启动记录。'; paint(); return;
    }
    const sequence = ++compareRequest;
    const current = () => host.open && sequence === compareRequest;
    comparing = true;
    status = '正在比较…';
    result = undefined;
    paint();
    try {
      const compared = await request<Result>('/api/boot-compare', {left_key:left.key, left_serial:left.serial, left_id:leftId,
        right_key:right.key, right_serial:right.serial, right_id:rightId}, '比较失败');
      if (!current()) return;
      if (!compared.counts || !Array.isArray(compared.clues) || !Array.isArray(compared.rows)) throw new Error('比较失败');
      result = compared;
      status = '对比完成。只显示变化处及前后两行。';
    } catch (error) {
      if (!current()) return;
      status = error instanceof Error ? error.message : '比较失败';
    }
    comparing = false;
    paint();
  }

  function open(selected: Pick<Board, 'key'> | undefined, available: (Omit<Board, 'serial'> & {serial?: string})[] = []) {
    devices = available.filter((board): board is Board => !!board.serial);
    if (!devices.length) return;
    invalidateRequests();
    const key = devices.find(board => board.key === selected?.key)?.key || devices[0].key;
    picks = {left:picker(key), right:picker(key)};
    if (!mounted) {
      // Existing Web packages serve the same dialog shell with static children.
      while (host.firstChild) host.removeChild(host.firstChild);
      host.addEventListener('close', () => { if (!host.open) invalidateRequests(); });
      mounted = true;
    }
    paint();
    if (!host.open) host.showModal();
    sides.forEach(side => { void fetchBoots(side); });
  }

  const registered = {open};
  Object.assign(global, {DeckLabBootCompare:registered});
  return registered;
})(window);
