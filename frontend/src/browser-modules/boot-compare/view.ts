export type Side = 'left' | 'right';
export interface Board {key: string; serial: string; label?: string}
export interface Boot {id: string; number: number; started?: string; marker?: string}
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
export interface Result {
  counts: {added: number; removed: number; changed: number};
  clues: {line: number; text: string}[];
  rows: DiffRow[];
  truncated?: boolean;
}
export interface Picker {device: string; boot: string; options: Boot[]}
interface DialogProps {
  devices: Board[];
  picks: Record<Side, Picker>;
  status: string;
  comparing: boolean;
  result?: Result;
  selectDevice(side: Side, key: string): void;
  selectBoot(side: Side, id: string): void;
  compare(): void;
  close(): void;
}

export function createDialogView({h, Fragment}: typeof import('preact')) {
  function changed(event: Event) { return (event.currentTarget as HTMLSelectElement).value; }

  type PickerProps = {side: Side; value: Picker; devices: Board[];
    selectDevice(key: string): void; selectBoot(id: string): void};
  function BootPicker({side, value, devices, selectDevice, selectBoot}: PickerProps) {
    return h('div', null, h('h3', null, side === 'left' ? '基准启动' : '目标启动'),
      h('label', null, '设备', h('select', {id:'bc-' + side + '-device', value:value.device,
        onChange:(event: Event) => { selectDevice(changed(event)); }}, devices.map(board =>
          h('option', {key:board.key, value:board.key}, (board.label || board.key) + ' · ' + board.serial)))),
      h('label', null, '启动次数', h('select', {id:'bc-' + side + '-boot', value:value.boot,
        onChange:(event: Event) => { selectBoot(changed(event)); }}, value.options.map(boot =>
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

  return ({devices, picks, status, comparing, result, selectDevice, selectBoot, compare, close}: DialogProps) =>
    h(Fragment, null,
      h('div', {className:'bc-head'}, h('div', null, h('strong', {id:'bc-title'}, '启动日志对比'),
        h('small', null, '左侧基准 · 右侧异常或目标启动')),
        h('button', {id:'bc-close', type:'button', onClick:close}, '关闭')),
      h('div', {className:'bc-pickers'}, (['left', 'right'] as const).map(side => h(BootPicker, {
        key:side, side, value:picks[side], devices,
        selectDevice:key => selectDevice(side, key), selectBoot:id => selectBoot(side, id),
      }))),
      h('div', {className:'bc-actions'}, h('span', {id:'bc-status', role:'status'}, status),
        h('button', {id:'bc-run', className:'pri', type:'button', disabled:comparing, onClick:compare}, '比较差异')),
      h(Comparison, {value:result}));
}
