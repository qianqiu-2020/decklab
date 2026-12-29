import type {Board, SerialWarning} from '../device-directory/model';
import {captureWarning} from '../device-directory/serial-conflict';
import type {WiringActions, WiringState} from './model';

const {h} = window.preact;

// Keep the quick start independent of board identification and the rack inventory.
// Never copy terminal text, a previous board's label or historical output into the guide.
export interface FirstPort {
  key:string;
  connection?:string;
  device:string;
  added?:boolean;
  name?:string;
  serial?:string;
  pending:boolean;
  managed:boolean;
  receiving:boolean;
  paused:boolean;
  warning?:{label:string; description:string; holder?:string};
}

export type FirstSnapshot = {state:'ready'; ports:FirstPort[]; warnings:SerialWarning[]; flashing:boolean|null; topology:boolean} |
  {state:'loading'|'denied'|'degraded'|'stale'};

export interface FirstBoards {
  watch:(notify:(snapshot:FirstSnapshot) => void) => () => void;
  current:(port:FirstPort) => boolean;
  open:(key:string) => void;
  openUSB:(view:'topology'|'flashing') => void;
  retry:() => void;
}

export function firstPorts(boards:Board[]):FirstPort[] {
  // A failed open still has the current device path, unlike an archive's
  // last_dev. Its connection_id is for diagnostics only.
  return boards.filter(board => board.key && board.dev && !board.controller &&
    (board.alive || board.serial_conflict || board.capture_paused || (board.fail_count ?? 0) > 0)).map(board => {
    const pending = board.state === 'pending';
    const managed = board.management_mode === 'port';
    const name = managed ? board.port_alias || board.label : board.attachment_label || (!pending ? board.label : undefined);
    return {
      key:board.key, connection:board.alive ? board.connection_id : undefined, device:board.dev!,
      name:name === board.dev ? undefined : name, serial:pending || managed ? undefined : board.serial, pending, managed,
      receiving:!!board.capture_started && (board.last_rx ?? 0) >= board.capture_started,
      paused:!!board.capture_paused, warning:captureWarning(board, text => text)
    };
  });
}

export function canOpenPort(state:WiringState) {
  const guide = state.guide;
  return guide?.step === 'access' && !state.busy && !state.degraded && !state.changes.size &&
    !guide.enrolling && !guide.renaming && !guide.leaving && !guide.reopenStation && guide.renameDraft === undefined;
}

function PortList({ports, state, actions}:{ports:FirstPort[]; state:WiringState; actions:WiringActions}) {
  return h('ul', {className:'first-ports'}, ports.map(port => {
    const {key, connection, name, device, serial, warning, paused, receiving} = port;
    const label = [name, serial !== name ? serial : ''].filter(Boolean).join(' · ');
    const status = warning?.label ?? (paused ? '采集已暂停' : !connection ? '等待采集' :
      receiving ? '已收到串口输出' : '等待串口输出');
    return h('li', {key:JSON.stringify([key, connection, device, serial]), 'data-alert':!!warning, 'data-new':port.added},
      h('div', {className:'first-port-id'},
        h('strong', {'data-i18n-ignore':''}, device),
        port.added && h('span', {className:'first-port-new'}, '新接入'),
        label && h('span', {'data-i18n-ignore':''}, label),
        port.managed ? h('span', null, '接口模式') : port.pending ? h('span', null, '待识别') : null),
      h('span', {'data-receiving':receiving && !!connection && !paused && !warning}, status),
      warning ? h('p', null, warning.holder && h('span', {'data-i18n-ignore':''}, warning.holder, ' · '), warning.description) :
        connection && !paused && h('button', {type:'button', className:'pri', disabled:!canOpenPort(state),
          'aria-label':'打开串口 ' + device, onClick:() => actions.guideOpenConsole(port)}, '打开串口'));
  }));
}

function AdapterWarnings({rows}:{rows:SerialWarning[]}) {
  return h('div', {className:'first-adapters'},
    h('strong', null, 'USB 串口未就绪'),
    rows.map(row => h('div', {className:'first-port-id'},
      h('span', {'data-i18n-ignore':''}, row.chip + ' · USB ' + row.port),
      row.brltty_rule && h('span', null, '匹配了 brltty 盲文设备规则'))),
    h('p', null, rows.some(row => row.platform === 'darwin')
      ? '已发现串口转换器，macOS 尚未列出串口。请核对芯片型号和驱动。'
      : '已检测到转接器，但串口驱动未绑定。关闭向导后，在设备列表展开「USB 串口未就绪」查看详情。'));
}

function Help({connected}:{connected:boolean}) {
  return h('details', {className:'first-port-help'},
    h('summary', null, connected ? '打开串口后没有输出？' : '找不到串口？'),
    h('ul', null,
      h('li', null, '确认板卡已供电，线接在日志串口（UART / Debug）。刷机口或仅充电的线可能没有串口。'),
      connected && h('li', null, '板端 TX → 转串口 RX　板端 RX → 转串口 TX　GND ↔ GND'),
      h('li', null, connected
        ? '板卡空闲时可能没有新输出。先看历史日志，或在下次正常开机时查看启动信息。'
        : '在 macOS 上检查 /dev/cu.*，在 Windows 设备管理器中查看 COM 端口，在 Linux 上检查 /dev/ttyUSB* 和 /dev/ttyACM*。'),
      h('li', null, '如果其他串口程序正在读取这个端口，请先结束那边的连接。这里会自动刷新。')));
}

function DemoHelp() {
  return h('details', {className:'first-port-help first-demo'},
    h('summary', null, '还没接板？试用演示工位'),
    h('p', null, '在装有 DeckLab 的电脑上，按系统选择一条命令。演示使用模拟板卡和临时数据。'),
    h('dl', null,
      h('dt', null, 'Ubuntu 终端'),
      h('dd', null, h('code', null, 'decklab-demo --port 0')),
      h('dt', null, 'macOS 终端'),
      h('dd', null, h('code', null, '"$HOME/Applications/DeckLab Station/decklab" demo --port 0')),
      h('dt', null, 'Windows 安装目录中的 PowerShell'),
      h('dd', null, h('code', null, '.\\decklab.exe demo --port 0'))),
    h('p', null, '已在 Mac 上运行前台预览时，也可在该预览的目录运行 ./decklab demo --port 0。'),
    h('p', null, '打开终端显示的地址，选 demo-k3 看模拟日志。结束时在终端按 Ctrl+C。'));
}

export function FirstBoard({state, actions}:{state:WiringState; actions:WiringActions}) {
  const snapshot = state.guide?.first;
  if (!snapshot) return null;
  const ready = snapshot.state === 'ready';
  const ports = ready ? snapshot.ports : [];
  const warnings = ready ? snapshot.warnings : [];
  const available = ports.filter(port => port.connection && !port.warning && !port.paused);
  const showFilter = ports.some(port => port.added) && ports.some(port => !port.added);
  const note = snapshot.state === 'loading' ? '正在检测日志串口…' :
    snapshot.state === 'denied' ? '当前没有工位管理权限。' :
    snapshot.state === 'degraded' ? '设备信息暂不可用，恢复后将自动刷新。' :
    snapshot.state === 'stale' ? '设备列表已过期，正在重新连接。' :
    !ports.length && !warnings.length ? '未检测到日志串口，接入后会自动显示。' :
    showFilter ? '已标出新接入的串口。' :
    available.length > 1 ? '按端口选择开发板。待识别的串口也能查看日志。' :
    available[0]?.pending ? '还没识别出板号，也可以先看日志。' : '';
  return h('section', {className:'wiring-guide first-board', 'aria-labelledby':'wiring-guide-step-title'},
    h('h2', {id:'wiring-guide-step-title', tabIndex:-1}, '先看串口日志'),
    h('p', null, '把开发板的日志串口接到工位电脑，给板卡供电。单板看日志无需配置机架、板控或网络。'),
    h('div', {className:'first-port-summary'},
      h('span', {role:'status'}, note),
      ready && snapshot.topology && !ports.length &&
        h('button', {id:'b-first-usb-topology', type:'button', 'aria-haspopup':'dialog', 'aria-controls':'usb-topology-dialog',
          disabled:!canOpenPort(state), onClick:() => actions.guideOpenUSB('topology')}, 'USB 拓扑'),
      showFilter && h('label', {className:'first-only-new'}, h('input', {type:'checkbox'}), '只看新接入的串口'),
      (snapshot.state === 'stale' || snapshot.state === 'degraded') &&
        h('button', {type:'button', onClick:actions.guideRefreshConsole}, '刷新设备列表')),
    ports.length > 0 && h(PortList, {ports, state, actions}),
    warnings.length > 0 && h(AdapterWarnings, {rows:warnings}),
    ready && snapshot.flashing === null && h('p', {role:'status'}, '正在确认 USB 刷机功能…'),
    ready && snapshot.flashing && h('div', {className:'first-usb-flash'},
      h('span', null, '板卡已进下载模式？只接刷机线就能刷写或制卡。'),
      h('button', {id:'b-first-usb-flash', type:'button', className:available.length ? '' : 'pri', 'aria-haspopup':'dialog',
        disabled:!canOpenPort(state), onClick:() => actions.guideOpenUSB('flashing')}, '仅接 USB 刷机')),
    ready && h(Help, {connected:!!available.length}),
    ready && !ports.length && !warnings.length && h(DemoHelp, null));
}
