import {wiringMode, type WiringActions, type WiringBoard, type WiringMode, type WiringState} from './model';
import {musePiPro, rackBoards} from './station-plan';
import {bayPorts, layerNames, museModel, port, RackDiagram, trayDownload, trayPlacement, traySafety} from './station-layout';

const {h, Fragment} = window.preact;

const wireColors = {
  red: {name:'红线', color:'#b52337'},
  white: {name:'白线', color:'#fff'},
  green: {name:'绿线', color:'#057349'},
  black: {name:'黑线', color:'#182127'},
};

type Point = [x: number, y: number];
type Crop = [left: number, top: number, width: number, height: number];
type Photo = {file: string; width: number; crop: Crop; alt: string};
type Lead = {wire: keyof typeof wireColors; at: Point; pin: string};
type Port = {at: Point; pin: string; slot?: number};

const boards: Record<WiringBoard, string> = {
  pico: 'K3 Pico-ITX',
  com260: 'K3 CoM260 Kit',
  'muse-pi-pro': musePiPro,
};

const picoPhoto = {file:'pico-overview.png', width:1280};
const comPhoto = {file:'com260-header.png', width:1280};
const musePhoto = {file:'muse-pi-pro.jpg', width:1068};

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

const controlPhotos: Record<WiringBoard, Photo> = {
  pico: {...picoPhoto, crop:[401, 244, 124, 65], alt:'Pico-ITX 按键放大图，接线焊脚位于各按钮靠板内的一侧。'},
  com260: {...comPhoto, crop:[238, 62, 675, 567], alt:'CoM260 Kit 俯视图，USB 接口朝下，J14 针脚从画面左侧开始计数。'},
  'muse-pi-pro': {...musePhoto, crop:[321, 477, 153, 121], alt:'MUSE Pi Pro 按键放大图，USB-A 接口在左侧。'},
};

const flashPhotos: Record<WiringBoard, Photo & Port> = {
  pico: {...picoPhoto, crop:[367, 237, 524, 505], at:[458, 678],
    alt:'Pico-ITX 俯视图，USB 接口朝下。', pin:'刷机 USB · 左下两个 USB-C 中靠右的 OTG 口'},
  com260: {...comPhoto, crop:[375, 126, 535, 500], at:[855, 578],
    alt:'CoM260 Kit 俯视图，USB 接口朝下。', pin:'刷机 USB · 网口右侧的 USB-C OTG 口'},
  'muse-pi-pro': {...musePhoto, crop:[191, 148, 706, 474], at:[795, 197],
    alt:'MUSE Pi Pro 俯视图，网口和 USB-A 接口朝左。', pin:'刷机 USB · 右上角供电与刷机共用的 USB-C 口'},
};

const serialPhotos: Record<WiringBoard, Photo & {leads: Lead[]}> = {
  pico: {file:'pico-uart.png', width:1280, crop:[467, 264, 277, 285], alt:'Pico-ITX 日志串口放大图，从左到右为 TX、RX、GND。',
    leads:[
      {wire:'white', at:[528, 458], pin:'板端 TX → 转串口 RX'},
      {wire:'green', at:[573, 458], pin:'板端 RX → 转串口 TX'},
      {wire:'black', at:[611, 458], pin:'板端 GND → 转串口 GND'},
    ]},
  com260: {...comPhoto, crop:[463, 158, 193, 113], alt:'CoM260 Kit J14 日志串口放大图。',
    leads:[
      {wire:'black', at:[563, 242], pin:'第 6 针 GND → 转串口 GND'},
      {wire:'white', at:[602, 242], pin:'第 9 针 UART_TXD → 转串口 RX'},
      {wire:'green', at:[614, 242], pin:'第 10 针 UART_RXD → 转串口 TX'},
    ]},
  'muse-pi-pro': {...musePhoto, crop:[690, 506, 184, 93], alt:'MUSE Pi Pro J24 排针放大图，使用靠板边的偶数排，从右端开始数。',
    leads:[
      {wire:'black', at:[787, 575], pin:'第 6 针 GND → 转串口 GND'},
      {wire:'white', at:[768, 575], pin:'第 8 针 DEBUG_TX → 转串口 RX'},
      {wire:'green', at:[749, 575], pin:'第 10 针 DEBUG_RX → 转串口 TX'},
    ]},
};

function controlLeads(board: WiringBoard, power: boolean): Lead[] {
  const wiring: Record<WiringBoard, Lead[]> = {
    pico: [
      {wire:'red', at:[469, 277], pin:'FDL 右脚 · REC'},
      {wire:'white', at:[453, 277], pin:'FDL 左脚 · GND'},
      {wire:'green', at:power ? [423, 277] : [483, 277], pin:power ? 'PWR 左脚 · POWERKEY' : 'RST 左脚 · RESET'},
      {wire:'black', at:power ? [438, 277] : [499, 277], pin:power ? 'PWR 右脚 · GND' : 'RST 右脚 · GND'},
    ],
    com260: [
      {wire:'red', at:[525, 242], pin:'第 3 针 · FC_REC'},
      {wire:'white', at:[538, 242], pin:'第 4 针 · GND'},
      {wire:'green', at:power ? [500, 242] : [551, 242], pin:power ? '第 1 针 · PWR_BTN' : '第 5 针 · SYS_RST'},
      {wire:'black', at:power ? [513, 242] : [563, 242], pin:power ? '第 2 针 · GND' : '第 6 针 · GND'},
    ],
    'muse-pi-pro': [
      {wire:'red', at:[374, 568], pin:'FDL 左脚 · 隔离触点'},
      {wire:'white', at:[402, 568], pin:'FDL 右脚 · 隔离触点'},
      {wire:'green', at:power ? [402, 520] : [402, 545], pin:power ? 'PWR 右脚 · POWERKEY' : 'RST 右脚 · RESET'},
      {wire:'black', at:power ? [374, 520] : [374, 545], pin:power ? 'PWR 左脚 · GND' : 'RST 左脚 · GND'},
    ],
  };
  return wiring[board];
}

function WiringPhoto({photo, leads = [], ports = [], className = ''}: {
  photo: Photo; leads?: Lead[]; ports?: Port[]; className?: string;
}) {
  const [left, top, width, height] = photo.crop;
  const position = ([x, y]: Point) => ({left:`${100 * (x - left) / width}%`, top:`${100 * (y - top) / height}%`});
  return h('figure', {className:('wiring-board-photo ' + className).trim(), style:{
    '--photo-max':'max(230px, min(23rem, 41dvh) * ' + (width / height) + ')',
    '--phone-photo':'max(188px, 23dvh * ' + (width / height) + ')', aspectRatio:`${width} / ${height}`}},
    h('img', {src:'/static/wiring/' + photo.file, alt:photo.alt, style:{
      width:`${100 * photo.width / width}%`, left:`${-100 * left / width}%`, top:`${-100 * top / height}%`,
    }}),
    leads.map(({wire, at}, index) => h('span', {key:wire, className:'wiring-photo-pin', 'data-wire':wire, 'aria-hidden':'true',
      style:{...position(at), '--wire-color':wireColors[wire].color}}, String(index + 1))),
    ports.map(port => h('span', {key:port.pin, className:'wiring-photo-port', 'aria-hidden':'true', 'data-controller-slot':port.slot,
      style:position(port.at)})));
}

function LeadList({leads}: {leads: Lead[]}) {
  return h('ol', {className:'wiring-pin-list'}, leads.map(({wire, pin}) => h('li', {key:wire},
    h('span', {className:'wiring-wire-key', style:{'--wire-color':wireColors[wire].color}}, wireColors[wire].name), pin)));
}

const slotValues: Record<WiringMode, string> = {serial:'serial', power:'0', reset:'1-3'};
function modeOf(value: string): WiringMode { return value === 'serial' ? 'serial' : value === '0' ? 'power' : 'reset'; }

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
  const serial = serialPhotos[board];
  const serialLeads: Lead[] = board === 'com260' && mode === 'reset'
    ? [{wire:'black', at:[513, 242], pin:'第 2 针 GND → 转串口 GND'}, ...serial.leads.slice(1)]
    : serial.leads;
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
        Object.entries(boards).map(([value, name]) => h('option', {key:value, value}, name)))),
      h('label', {className:'ft-field'}, '接线方式',
        h('select', {id:'wiring-diagram-slot', value:slotValues[mode], 'aria-describedby':'wiring-diagram-slot-help',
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
    current ? h('div', {className:'wiring-bay-sequence'},
      h('div', {className:'wiring-strip'},
        h('strong', {'aria-live':'polite'}, (index+1)+' / '+installed.length+' · ', layerNames[current.layer],
          ' · '+boards[board]+' · ', mode === 'serial' ? '只接日志串口' : power ? '电源键' : '复位键'),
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
          h('h3', null, boards[board]),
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
      page === 'uart' ? h(Fragment, null,
        h(WiringPhoto, {photo:serial, leads:serialLeads, className:'wiring-console-photo'}),
        h('div', null, h(LeadList, {leads:serialLeads}),
          board === 'muse-pi-pro' ? h('p', null, '使用 J24 靠板边的偶数排，从靠 USB-C 的一端依次为 2、4、6、8、10。') : null,
          board === 'com260' && h('p', null, '按 J14 丝印核对 TX、RX，黑线接空闲 GND。'),
          h('p', {className:'wiring-polarity'}, '以转接器丝印为准，VCC 留空。'))) :
      page === 'controller' ? h(Fragment, null,
        h(WiringPhoto, {photo:controllerPhoto, ports:physicalSlots}),
        h('div', null,
          h('h3',null, socket ? [layerNames[socket.layer], ' → PCB1 · ', physicalSlots[0].pin, ' Board'+socket.slot] : 'PCB1'),
          h('div',{className:'wiring-jacks'},
            [2,0,3,1].map(slot => h('span',{key:slot,'data-match':physicalSlots.some(p=>p.slot === slot)},
              controllerPositions[slot].pin,' Board'+slot))))) :
      page === 'usb' ? h(Fragment, null,
        h(WiringPhoto, {photo:flash, ports:[flash]}),
        h('div', null, h('h3', null, flash.pin), h('p', null, board === 'muse-pi-pro'
          ? '使用支持数据传输的 USB-C 线。刷机口同时承担板卡供电。'
          : '使用支持数据传输的 USB-C 线，开发板另行供电。'))) :
      h(Fragment, null,
        h(WiringPhoto, {photo:controlPhotos[board], leads}),
        h('div', null, h(LeadList, {leads}),
          power && board !== 'muse-pi-pro' && h('p', null, 'PCB1 四个 USB 口对面是 DC IN，侧边是 DC OUT。'),
          power ? h('p', null, bay && board === 'pico' ? '本层由独立适配器经 DC 转 ATX 供电。' : board === 'muse-pi-pro'
            ? '槽位 0 使用与板卡匹配的 USB-C PD 供电。'
            : board === 'com260' ? '槽位 0 使用受控供电时，适配器接控制板 DC IN。DC OUT 用配套 DC 转 DC 线接 CoM260 的 DC IN。'
            : '槽位 0 使用受控供电时，适配器接控制板 DC IN。Pico 端需要 DC 转 ATX 线，请核对与 DC OUT 的转接方式。') : null,
          board === 'muse-pi-pro' ? h(Fragment, null,
            h('p', null, '网口和 USB-A 朝左，从上到下为 PWR、RST、FDL。'),
            h('p', {className:'wiring-polarity'},
              'MUSE Pi Pro 的 FDL 需要隔离常开触点跨接两个焊脚。红白线须为隔离输出，白线不能接地。')) :
            h('p', null, '按控制板出线端辨色，红白接 REC。'),
          board === 'pico' ? h(Fragment, null,
            h('p', null, 'Pico V1.1 · USB 朝下，PWR → FDL → RST，各接靠板内的两脚。'),
            h('p', {className:'wiring-polarity'},
              'Pico-ITX 的绿黑线不能反接。断电后用万用表通断档复核黑线所接焊脚与板上 GND 导通。反接可能导致串口无输出，纠正后要重新插拔电源。')) : null))));
}
