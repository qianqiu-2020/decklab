import {wiringMode, type WiringActions, type WiringBoard, type WiringMode, type WiringState} from './model';
import {musePiPro, rackBoards} from './station-plan';
import {bayPorts, layerNames, museModel, port, RackDiagram, trayDownload, trayPlacement, traySafety} from './station-layout';
import {ControlCable} from './control-cable';
import {switchPads, wireColors} from './control-contacts';

const {h, Fragment} = window.preact;

type Point = [x: number, y: number];
type Crop = [left: number, top: number, width: number, height: number];
type Photo = {file: string; width: number; crop: Crop; alt: string};
type Lead = {wire: keyof typeof wireColors; at: Point; pin: string; position?: number};
type ControlLead = Lead & {position:number};
type Port = {at: Point; pin: string; slot?: number};

export const wiringBoards: Record<WiringBoard, string> = {
  pico: 'K3 Pico-ITX',
  com260: 'K3 CoM260 Kit',
  'muse-pi-pro': musePiPro,
};

const picoPhoto = {file:'pico-overview.png', width:1280};
const comPhoto = {file:'com260-header.png', width:1280};
const musePhoto = {file:'muse-pi-pro.jpg', width:1068};
const comOverview: Photo = {...comPhoto, crop:[375,126,535,500],
  alt:'CoM260 Kit 俯视图，USB 接口朝下，J14 针脚从画面左侧开始计数。'};
const comHeader: Photo = {...comPhoto, crop:[485,182,169,78], alt:'CoM260 Kit 的 J14 共 12 根，从左侧 PWR_BTN 开始数。'};

const controllerPhoto: Photo = {
  file:'controller-slots.png', width:1440, crop:[350, 320, 635, 451],
  alt:'面向四槽位控制器接口，左上 Board2、左下 Board3、右上 Board0、右下 Board1。',
};
const controllerPositions: Port[] = [
  {at:[672, 628], pin:'右上', slot:0},
  {at:[680, 682], pin:'右下', slot:1},
  {at:[511, 606], pin:'左上', slot:2},
  {at:[520, 672], pin:'左下', slot:3},
];

function ControllerJacks({ports}: {ports: Port[]}) {
  return h('div', {className:'wiring-jacks'},
    [2,0,3,1].map(slot => h('span', {key:slot, 'data-match':ports.some(p => p.slot === slot)},
      controllerPositions[slot].pin, ' Board'+slot)));
}

function BoardZeroPower({board}: {board: WiringBoard}) {
  if (board === 'com260') return h(Fragment, null,
    h('p', null, 'PCB1 四个 USB 口对面是 DC IN，侧边是 DC OUT。'),
    h('p', null, '只用一只适配器，接 PCB1 的 DC IN。DC OUT 用配套 DC 转 DC 线接 CoM260 的 DC IN。'),
    h('p', {className:'log-note'}, '接电前核对电压、极性、插头和额定电流。如果开发板单独供电，两个圆口都留空。'));
  return h('p', null, board === 'pico'
    ? 'Pico-ITX 用独立适配器经 DC 转 ATX 线供电。'
    : '槽位 0 使用与板卡匹配的 USB-C PD 供电。',
    'PCB1 的两个圆口留空，Board0 仍可控制电源键。');
}

// Each step is also a direct entry point. The rack plan never selects a real slot.
export function SlotGuide({advice, showPorts = true}: {advice:string; showPorts?:boolean}) {
  return h('div', {className:'wiring-slot-guide', id:'wiring-slot-guide', role:'note'},
    h('div', null,
      h('strong', null, '按 ESP32 上的实际插口选 Board0–3，每口接一块板。'),
      h('p', null, 'Board0 接电源键和下载键。除复位和进刷机模式外，还能开机、唤醒、强制关机。'),
      h('p', null, 'Board1–3 接复位键和下载键，只能复位和进刷机模式。'),
      h('p', null, advice)),
    showPorts && h('div', {className:'wiring-slot-face'}, '正对 PCB1 接口', h(ControllerJacks, {ports:[]})));
}

const controlPhotos: Record<WiringBoard, Photo> = {
  pico: {...picoPhoto, crop:[401, 244, 124, 65], alt:'Pico-ITX 按键放大图，接线焊脚位于各按钮靠板内的一侧。'},
  com260: comHeader,
  'muse-pi-pro': {...musePhoto, crop:[321, 477, 153, 121], alt:'MUSE Pi Pro 按键放大图，USB-A 接口在左侧。'},
};

const flashPhotos: Record<WiringBoard, Photo & Port> = {
  pico: {...picoPhoto, crop:[367, 237, 524, 505], at:[458, 678],
    alt:'Pico-ITX 俯视图，USB 接口朝下。', pin:'刷机 USB · 左下两个 USB-C 中靠右的 OTG 口'},
  com260: {...comOverview, at:[855, 578],
    alt:'CoM260 Kit 俯视图，USB 接口朝下。', pin:'刷机 USB · 网口右侧的 USB-C OTG 口'},
  'muse-pi-pro': {...musePhoto, crop:[191, 148, 706, 474], at:[795, 197],
    alt:'MUSE Pi Pro 俯视图，网口和 USB-A 接口朝左。', pin:'刷机 USB · 右上角供电与刷机共用的 USB-C 口'},
};

// Position in the photo, not the schematic's pin number. J14 starts at
// PWR_BTN on the left. Aim at the exposed pins, not the pads below them.
function j14Lead(wire: Lead['wire'], position: number, signal: string): ControlLead {
  return {wire, position, at:[499.8 + (position - 1) * 12.77, 207], pin:'左起第 '+position+' 根 · '+signal};
}

// J24's outside row starts by the mounting hole. Skip both supply pins.
function j24Position(position: number): Point {
  return [823.5 - (position - 1) * 18.9, 577.5];
}
function j24Lead(wire: Lead['wire'], position: number, signal: string): Lead {
  return {wire, position, at:j24Position(position), pin:'右起第 '+position+' 根 · '+signal};
}

const serialPhotos: Record<WiringBoard, Photo & {leads: Lead[]}> = {
  pico: {file:'pico-uart.png', width:1280, crop:[467, 264, 277, 285], alt:'Pico-ITX 日志串口放大图，从左到右为 TX、RX、GND。',
    leads:[
      {wire:'white', at:[528, 458], pin:'板端 TX → 转串口 RX'},
      {wire:'green', at:[573, 458], pin:'板端 RX → 转串口 TX'},
      {wire:'black', at:[611, 458], pin:'板端 GND → 转串口 GND'},
    ]},
  com260: {...comHeader,
    leads:[
      j14Lead('black', 6, 'GND → 转串口 GND'),
      j14Lead('white', 9, 'UART_TXD → 转串口 RX'),
      j14Lead('green', 10, 'UART_RXD → 转串口 TX'),
    ]},
  'muse-pi-pro': {...musePhoto, crop:[691, 524, 184, 86], alt:'MUSE Pi Pro 的 J24 外排。从右侧螺丝孔往左，空两根，接第 3、4、5 根。',
    leads:[
      j24Lead('black', 3, 'GND → 转串口 GND'),
      j24Lead('white', 4, 'TX → 转串口 RX'),
      j24Lead('green', 5, 'RX → 转串口 TX'),
    ]},
};

function controlLeads(board: WiringBoard, power: boolean): ControlLead[] {
  if (board !== 'com260') return switchPads(board, power).filter(pad => pad.connected);
  return [
    j14Lead('red', 3, 'FC_REC'), j14Lead('white', 4, 'GND'),
    j14Lead('green', power ? 1 : 5, power ? 'PWR_BTN' : 'SYS_RST'),
    j14Lead('black', power ? 2 : 6, 'GND'),
  ].sort((a,b) => a.position - b.position);
}

function WiringPhoto({photo, leads = [], unused = [], ports = [], serial = false}: {
  photo: Photo; leads?: Lead[]; unused?: ControlLead[]; ports?: Port[]; serial?: boolean;
}) {
  const [left, top, width, height] = photo.crop;
  const position = ([x, y]: Point) => ({left:`${100 * (x - left) / width}%`, top:`${100 * (y - top) / height}%`});
  const outside = photo === serialPhotos['muse-pi-pro'];
  return h('figure', {className:serial ? 'wiring-board-photo wiring-console-photo' : 'wiring-board-photo',
    'data-header':(photo.file === comHeader.file && leads.length > 0) || outside, 'data-outside':outside, style:{
    '--photo-max':'max(230px, min(23rem, 41dvh) * ' + (width / height) + ')',
    '--phone-photo':'max(188px, 23dvh * ' + (width / height) + ')', aspectRatio:`${width} / ${height}`}},
    h('img', {src:'/static/wiring/' + photo.file, alt:photo.alt, style:{
      width:`${100 * photo.width / width}%`, left:`${-100 * left / width}%`, top:`${-100 * top / height}%`,
    }}),
    outside && [1,2].map(n => h('span', {key:n, className:'wiring-skip-pin', 'aria-hidden':'true',
      style:position(j24Position(n))}, String(n))),
    unused.map(pad => h('span', {key:'skip'+pad.position, className:'wiring-unused-pad', 'aria-hidden':'true',
      style:position(pad.at)}, String(pad.position))),
    leads.map(({wire, at, position:ordinal}, index) => h('span', {key:wire, className:'wiring-photo-pin', 'data-wire':wire, 'aria-hidden':'true',
      style:serial ? {...position(at), '--wire-color':wireColors[wire].color} : position(at)}, String(ordinal ?? index + 1))),
    ports.map(port => h('span', {key:port.pin, className:'wiring-photo-port', 'aria-hidden':'true', 'data-controller-slot':port.slot,
      style:position(port.at)})));
}

function J14Key() {
  return h('div', {className:'wiring-j14-key'},
    h('a', {href:'/static/wiring/'+comPhoto.file, target:'_blank', rel:'noopener noreferrer', title:'查看整板图'},
      h(WiringPhoto, {photo:comOverview, ports:[{at:[568,216], pin:'J14'}]})),
    h('div', null, h('strong', null, 'USB 口朝下，J14 从左往右数。'),
      h('p', null, '左端 PWR_BTN 算第 1 根。图中数字按位置数，查手册请核对信号名。')));
}

// Share the exact crop, orientation and pin positions with the live terminal.
export function SerialWiring({board, mode = 'serial'}: {board: WiringBoard; mode?: WiringMode}) {
  const serial = serialPhotos[board];
  const serialLeads: Lead[] = board === 'com260' && mode === 'reset'
    ? [j14Lead('black', 2, 'GND → 转串口 GND'), ...serial.leads.slice(1)]
    : serial.leads;
  return h(Fragment, null,
    h(WiringPhoto, {photo:serial, leads:serialLeads, serial:true}),
    h('div', null, h('h3', null, 'USB 转串口线 · 只接三根'),
      board === 'muse-pi-pro' && h('p', null, '只看 J24 靠板边的外排。从图右侧螺丝孔往左数，前两根留空，从第 3 根开始连续接三根。'),
      board === 'com260' && h(J14Key, null),
      board === 'com260' && mode === 'serial' && h('p', null, '若第 6 根已接复位控制线，串口 GND 改接第 2 根。'),
      h(WireList, {leads:serialLeads, numbered:board === 'pico'}),
      h('p', {className:'wiring-polarity'}, '针脚上的颜色对应配套串口线的母头。其他线按转接器的 TX、RX、GND 标记接。开发板单独供电，转接器的电源线不接，线头单独绝缘。')));
}

function WireList({leads, numbered}: {leads: Lead[]; numbered:boolean}) {
  return h('ul', {className:'wiring-pin-list wiring-pad-list'}, leads.map(({wire, pin, position}, index) =>
    h('li', {key:wire},
      numbered && h('span', {className:'wiring-pad-number'}, position ?? index + 1),
      h('span', null, pin),
      h('span', {className:'wiring-wire-key', style:{'--wire-color':wireColors[wire].color}}, wireColors[wire].name))));
}

const slotValues: Record<WiringMode, string> = {serial:'serial', power:'0', reset:'1-3'};
function modeOf(value: string): WiringMode { return value === 'serial' ? 'serial' : value === '0' ? 'power' : 'reset'; }

function BoardPrep({board, power}: {board:WiringBoard; power:boolean}) {
  if (board === 'com260') return h('p', {className:'wiring-prep'}, 'CoM260 直接用 J14 公针，无需另焊引线。');
  return h('div', {className:'wiring-prep'},
    h('strong', null, '装架前，检查板上有没有 4 根带公头的引线。'),
    h('p', null, power ? '还没有？断电拔线，请硬件同事从 FDL 下载键和 PWR 电源键各焊出两根，逐根标记并绝缘。'
      : '还没有？断电拔线，请硬件同事从 FDL 下载键和 RST 复位键各焊出两根，逐根标记并绝缘。'),
    h('p', null, h('strong', null, '板端飞线颜色和摆放顺序都不固定。')),
    h('p', null, '断电后从公头沿线找到焊点，按键名和左右脚做标记。无法确认时先别接。'));
}

function ControlGuide({board, slot, leads}: {board: WiringBoard; slot:string; leads: ControlLead[]}) {
  return h('div', {className:'wiring-control-guide'},
    h('h3', null, 'ESP32 专用 USB 控制线'),
    h('p', null, '一个 Board 口接一根专用线，红、白、绿、黑四个母头按线色区分。日志串口另用一根线。'),
    h(ControlCable, {slot, leads, header:board === 'com260'}));
}

const steps = [
  ['place', '放板', ''],
  ['uart', '日志串口', '接日志串口'],
  ['control', '控制线', '接控制线'],
  ['controller', '控制器槽位', '接控制器槽位'],
  ['usb', '刷机 USB', '接刷机 USB'],
] as const;

function diagrams(mode: WiringMode) {
  return mode === 'serial' ? steps.slice(0, 2) : steps;
}

// A planned bay has an illustrated control port even before a controller
// is connected. Keep the actual detection mode and selected slot separate.
function illustration(state: WiringState) {
  const guide = state.guide!;
  const rack = guide.plan && rackBoards(guide.plan);
  const installed = rack?.filter(b => b.board !== 'empty') ?? [];
  const index = installed.findIndex(b => b.layer === guide.diagramBay);
  const current = installed[index];
  const edit = guide.diagramChanges?.[guide.diagramBay ?? 0];
  // Retain the physical position when previewing a replacement. The original
  // power path and PCB1 socket may no longer apply to a manual combination.
  const bay = edit ? undefined : current;
  const board: WiringBoard = bay ? bay.board === musePiPro ? 'muse-pi-pro' : bay.board === 'Pico' ? 'pico' : 'com260'
    : edit?.board ?? 'pico';
  const mode: WiringMode = bay ? bay.slot === 0 ? 'power' : 'reset' : edit?.mode ?? wiringMode(state);
  const photo = guide.photo ?? 'place';
  const page = mode === 'serial' && photo !== 'place' ? 'uart' : photo;
  const photos = diagrams(mode);
  const next = photos[photos.findIndex(([id]) => id === page) + 1];
  return {rack, installed, index, current, bay, board, mode, page, photos, next,
    previousBay:installed[index - 1], nextBay:current && installed[index + 1]};
}

export function nextDiagram(state: WiringState) {
  const {next, nextBay} = illustration(state);
  return {photo:next, layer:nextBay?.layer};
}

export function WiringDiagram({state, actions}: {state: WiringState; actions: WiringActions}) {
  const guide = state.guide!;
  const {rack, installed, index, current, bay, board, mode, page, photos, previousBay, nextBay} = illustration(state);
  const power = mode === 'power';
  const leads = controlLeads(board, power);
  const flash = flashPhotos[board];
  // A board-only swap keeps the planned socket. A different control mode
  // needs the generic pinout until the user updates the rack assignment.
  const socket = current && mode === (current.slot === 0 ? 'power' : 'reset') ? current : undefined;
  const physicalSlots = controllerPositions.filter(p => socket ? p.slot === socket.slot : (p.slot === 0) === power);

  const picker = h('div', {className:'wiring-guide-picker'},
      !!installed.length && h('label', {className:'ft-field'}, '按机架层查看',
        h('select', {id:'wiring-diagram-bay', value:current?.layer ?? 0,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
            const item = installed.find(b => b.layer === Number(event.currentTarget.value));
            if (!item) return actions.guideDiagram(board, mode, true);
            actions.guideBay(item.layer);
          }}, h('option', {value:0}, '手动选板'),
        installed.map(b => h('option', {key:b.layer, value:b.layer}, layerNames[b.layer], ' · ',
          guide.diagramChanges?.[b.layer] ? '本层已修改' : b.board+' · Board'+b.slot)))),
      h('label', {className:'ft-field'}, '接线图板型',
        h('select', {id:'wiring-diagram-board', value:board, onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) =>
          actions.guideDiagram(event.currentTarget.value as WiringBoard, mode)},
        Object.entries(wiringBoards).map(([value, name]) => h('option', {key:value, value}, name)))),
      h('label', {className:'ft-field'}, '接线方式',
        h('select', {id:'wiring-diagram-slot', value:slotValues[mode], 'aria-describedby':'wiring-slot-guide wiring-diagram-slot-help',
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) =>
          actions.guideDiagram(board, modeOf(event.currentTarget.value))},
        h('option', {value:'serial'}, '只接日志串口'),
        h('option', {value:'0'}, '槽位 0 · 电源键'),
        h('option', {value:'1-3'}, '槽位 1–3 · 复位键（接法相同）'))));

  return h('section', {className:'wiring-guide wiring-diagram'},
    h('div', {className:'wiring-stage-head'},
      h('h2', {id:'wiring-guide-step-title', tabIndex:-1}, guide.multiple ? '全部接好后再识别' : '接好一块，识别一块'),
      h('div', {className:'station-tools', role:'group', 'aria-label':'接线顺序'},
        [false, true].map(multiple => h('button', {type:'button', key:String(multiple), 'aria-pressed':!!guide.multiple === multiple,
          onClick:() => actions.guideMultiple(multiple)}, multiple ? '一次接多块' : '逐块接线')))),
    h(SlotGuide, {showPorts:page !== 'controller', advice:current
      ? '展开「手动修改」选择接线方式。只看日志选「只接日志串口」，接板控按实际插口选槽位。'
      : '只看日志选「只接日志串口」。接板控时按实际插口选槽位。'}),
    current ? h('div', {className:'wiring-bay-sequence'},
      h('div', {className:'wiring-strip'},
        h('strong', {'aria-live':'polite'}, (index+1)+' / '+installed.length+' · ', layerNames[current.layer],
          ' · '+wiringBoards[board]+' · ', mode === 'serial' ? '只接日志串口' : power ? '电源键' : '复位键'),
        h('div', {className:'station-tools', role:'group', 'aria-label':'按层接线'},
          h('button', {type:'button', disabled:!previousBay, onClick:() => actions.guideBay(previousBay.layer, true)}, '上一层'),
          h('button', {type:'button', disabled:!nextBay, onClick:() => actions.guideBay(nextBay.layer, true)}, '下一层'),
          !bay && h('button', {type:'button', onClick:actions.guideRestore}, '恢复本层'))),
      h('details', {className:'wiring-adjustments'},
        h('summary', null, '手动修改'), picker,
        h('p', {className:'log-note'}, '只调整本次接线图。长期换板请在工位全景修改。'))) : picker,
    h('div', {className:'wiring-strip'},
      current && h('strong', {className:'wiring-bay-note'}, layerNames[current.layer],
        ' · '+(mode === 'serial' ? 'UART '+port(2*current.layer) : bayPorts(current.layer)),
        socket && ' · Board'+socket.slot, !bay && [' · ', '本层已修改']),
      h('p', {id:'wiring-diagram-slot-help', className:'log-note'}, guide.multiple
        ? '断电接线，每块板标好串口。'
        : mode === 'serial' ? '日志串口可看日志、登录终端。' : '断电接线 · 识别时再选实际槽位')),
    h('div', {className:'station-tools wiring-photos', role:'group', 'aria-label':'查看接线图'},
      photos.map(([id, name]) =>
        h('button', {key:id, type:'button', 'data-photo':id, 'aria-pressed':page === id, onClick:() => actions.guidePhoto(id)}, name))),
    h('div', {className:'wiring-board-illustrated', key:page},
      page === 'place' ? h(Fragment, null,
        rack && (bay || !installed.length) ? h(RackDiagram, {boards:rack, focus:bay?.layer ?? 0})
          : board === 'muse-pi-pro' ? h(WiringPhoto, {photo:flash})
          : h('img', {src:'/static/wiring/u4f-rack.jpg', alt:'装好四块开发板与底部控制板的 U4-F 机架'}),
        h('div', null,
          h('h3', null, wiringBoards[board]),
          mode !== 'serial' && h(BoardPrep, {board, power}),
          h('p', null, '先断电拔线，平放通用托盘，左前弹扣朝自己。从正上方放入板卡。'),
          h('p', null, trayPlacement[board]),
          board === 'muse-pi-pro' && h('p', {className:'log-note'}, museModel),
          h('p', null, '检查板底和线束，托底水平推入导轨。', traySafety),
          bay && h('p', null, bay.switched ? 'CoM260 前面板左边的圆口接 PCB1 DC OUT。'
            : board === 'muse-pi-pro' ? '使用支持供电和数据的 USB-C 接口，先核对供电能力。'
            : board === 'pico' ? '本层由独立适配器经 DC 转 ATX 供电。' : 'CoM260 前面板左边的圆口接独立适配器。'),
          h('p', null, trayDownload()),
          h('a', {href:'/static/wiring/u4f-lite-assembly.jpg', target:'_blank', rel:'noopener noreferrer'}, '轻量版十步装配图'),
          ' · ', h('a', {href:'/static/wiring/u4f-assembly.jpg', target:'_blank', rel:'noopener noreferrer'}, '查看原版十步装配图'))) :
      page === 'uart' ? h(SerialWiring, {board, mode}) :
      page === 'controller' ? h(Fragment, null,
        h(WiringPhoto, {photo:controllerPhoto, ports:physicalSlots}),
        h('div', null,
          h('h3',null, socket ? [layerNames[socket.layer], ' → PCB1 · ', physicalSlots[0].pin, ' Board'+socket.slot] : 'PCB1'),
          h('p', null, '用 USB 数据线把 ESP32 背面的 USB-C 接到工位电脑，给控制板供电并收发串口指令。'),
          h(ControllerJacks, {ports:physicalSlots}),
          h('p', null, '只选一个 Board 口插 ESP32 专用 USB 控制线。另一端四个母头接开发板，勿插电脑或 USB 数据口。'),
          power && h(BoardZeroPower, {board}))) :
      page === 'usb' ? h(Fragment, null,
        h(WiringPhoto, {photo:flash, ports:[flash]}),
        h('div', null, h('h3', null, flash.pin), h('p', null, board === 'muse-pi-pro'
          ? '使用支持数据传输的 USB-C 线。刷机口同时承担板卡供电。'
          : '使用支持数据传输的 USB-C 线，开发板另行供电。'))) :
      h(Fragment, null,
        h(ControlGuide, {board, leads, slot:socket ? String(socket.slot) : power ? '0' : '1–3'}),
        h('div', null, h('h3', null, wiringBoards[board]), h(BoardPrep, {board, power}),
          board === 'com260' && h(J14Key, null)),
        h('div', {className:'wiring-pad-photo'},
          board !== 'com260' && h('p', null, board === 'pico'
            ? 'Pico V1.1 · 元件面朝上，USB 朝下。从左到右为 PWR、FDL、RST，只看靠板内的两脚。'
            : '网口和 USB-A 朝左，从上到下为 PWR、RST、FDL。'),
          h(WiringPhoto, {photo:controlPhotos[board], leads,
            unused:board === 'com260' ? [] : switchPads(board, power).filter(pad => !pad.connected)}),
          board !== 'com260' && h('p', null, '蓝色编号标焊点，虚线圈留空。')),
        h('div', null, h(WireList, {leads, numbered:board !== 'com260'}),
          power && h(BoardZeroPower, {board}),
          board === 'muse-pi-pro' && h('p', {className:'wiring-polarity'},
            'MUSE Pi Pro 的 FDL 只接隔离常开触点。控制线的红白两路须隔离，白线母头不能接地。'),
          board === 'pico' && h('p', {className:'wiring-polarity'},
            'Pico-ITX 的绿线母头和黑线母头不能反接。断电后用万用表通断档复核黑线母头所接焊脚与板上 GND 导通。反接可能导致串口无输出，纠正后要重新插拔电源。')))));
}
