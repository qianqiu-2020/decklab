import {boardTypes, defaults, rackBoards, type RackLayout, type BoardType} from './station-plan';
const {h} = window.preact;

const storageKey = 'decklab.u4f.layout.v1';
export const layerNames = ['全部','第 1 层','第 2 层','第 3 层','第 4 层'];
export const port = (n: number) => String(n).padStart(2,'0');
export const bayPorts = (layer: number) => 'OTG '+port(2*layer-1)+' · UART '+port(2*layer)+' · LAN '+layer;
type Boards = ReturnType<typeof rackBoards>;

function readRack(): RackLayout {
  try {
    const {bays, acrylic, slot0} = JSON.parse(localStorage.getItem(storageKey) || '{}');
    if (Array.isArray(bays) && bays.length === 4 && bays.every(b => boardTypes.includes(b)) &&
        Array.isArray(acrylic) && acrylic.length === 4 && acrylic.every(v => typeof v === 'boolean') &&
        Number.isInteger(slot0) && slot0 >= 0 && slot0 <= 4 && bays[slot0-1] !== 'empty') {
      return {bays, acrylic, slot0};
    }
  } catch { /* A blocked or corrupt browser store must not prevent wiring. */ }
  return {bays:defaults.bays, acrylic:defaults.acrylic, slot0:0};
}

export function diagramLayer({bays, slot0}: RackLayout, focus: number) {
  const custom = slot0 !== 0 || bays.some((board,i) => board !== defaults.bays[i]);
  return focus || (custom ? bays.findIndex(b => b !== 'empty')+1 : 0) || undefined;
}

// The wiring and assembly tabs can be opened directly from the access step,
// without mounting the 3D viewer first.
export function initialRackPlan() {
  const plan = {...defaults, ...readRack(), focus:0, detail:false, chosen:50};
  return {plan, diagramBay:diagramLayer(plan, plan.focus)};
}

export function saveRack({bays, acrylic, slot0}: RackLayout) {
  try { localStorage.setItem(storageKey, JSON.stringify({bays, acrylic, slot0})); }
  catch { /* The current guide can still keep its working copy. */ }
}

export function trayNote(boards: Boards) {
  const pico = boards.filter(b => b.board === 'Pico').length;
  const com = boards.filter(b => b.board === 'CoM260').length;
  if (pico === 3 && com === 1) return null;
  return h('p', {className:'station-trays'}, '所需托盘', ' · Pico × '+pico+'  /  CoM260 × '+com, '。整套 3MF 固定为 3 只 Pico 和 1 只 CoM260。');
}

type SetupProps = {
  boards: Boards;
  focus: number;
  layout: RackLayout;
  selectLayer: (layer: number) => void;
  change: (layout: RackLayout, focus: number) => void;
};
export function RackSetup({boards, focus, layout, selectLayer, change}: SetupProps) {
  const {bays, acrylic, slot0} = layout;
  const occupied = boards.filter(b => b.board !== 'empty');
  const active = occupied.find(b => b.slot === 0);
  return h('div', {className:'station-layers', role:'group', 'aria-label':'从下往上选层'},
    h('div', {className:'station-bay-head'},
      h('strong', null, '每层放什么板'),
      h('button', {type:'button', id:'station-reset', onClick:() =>
        change({bays:defaults.bays, acrylic:defaults.acrylic, slot0:0}, 0)}, '恢复示例')),
    h('div', {className:'station-bays'}, [...boards].reverse().map(({board, layer, slot}) =>
      h('div', {key:layer, className:'station-bay', 'data-board':board, 'data-selected':focus === layer},
        h('button', {type:'button', 'data-layer':layer, 'aria-pressed':focus === layer, disabled:board === 'empty',
          onClick:() => selectLayer(layer)}, layerNames[layer]),
        h('select', {'data-bay':layer, value:board, 'aria-label':layerNames[layer]+'板型',
          onChange:(e: Event) => {
            const value = (e.currentTarget as HTMLSelectElement).value as BoardType;
            const next = bays.map((b,i) => i+1 === layer ? value : b);
            change({bays:next, acrylic, slot0:next[slot0-1] === 'empty' ? 0 : slot0}, value === 'empty' ? 0 : layer);
          }}, boardTypes.map(value => h('option', {key:value, value}, value === 'empty' ? '空层' : value))),
        h('small', {'data-slot':board === 'empty' ? undefined : slot}, board === 'empty' ? '—' : 'Board'+slot),
        board !== 'empty' && h('span', {className:'station-bay-ports'}, bayPorts(layer))))),
    h('div', {className:'station-bay-foot'},
      h('button', {type:'button', 'data-layer':0, 'aria-pressed':!focus, onClick:() => selectLayer(0)}, '全部'),
      h('label', null, 'Board0', h('select', {value:slot0, id:'station-slot0', disabled:!occupied.length,
        'aria-label':'Board0 对应层', onChange:(e: Event) => {
          const value = Number((e.currentTarget as HTMLSelectElement).value);
          change({bays, acrylic, slot0:value}, value);
        }},
      h('option', {value:0, title:'自动优先选 CoM260。仅用于模拟。'}, '自动'), occupied.map(b => h('option', {key:b.layer, value:b.layer}, layerNames[b.layer]))))),
    h('small', {className:'station-assignment', 'aria-live':'polite'},
      active ? [layerNames[active.layer], ' · Board0 · ', active.switched ? 'DC 转 DC 受控供电' : '电源键，供电直连']
        : 'Board0 空闲，DC OUT 未接。'));
}

// A live alternative to the example photo for a custom rack or browsers without WebGL.
export function RackDiagram({boards, focus}: {boards: Boards; focus: number}) {
  return h('div', {className:'station-map', role:'group', 'aria-label':'按层接线表'},
    [...boards].reverse().map(({board, layer, slot, switched}) =>
      h('div', {key:layer, 'data-active':focus === layer},
        h('b', null, layerNames[layer]), board === 'empty' ? h('span', null, '空层') : [
          h('strong', null, board),
          h('span', null, 'Board'+slot+' · ', switched ? 'DC OUT' : board === 'Pico' ? 'DC 转 ATX' : '独立供电'),
          h('small', null, bayPorts(layer)),
        ])),
    h('b', null, 'PCB1 · USB 09'));
}
