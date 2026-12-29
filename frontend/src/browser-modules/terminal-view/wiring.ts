import type {WiringBoard} from '../control-slots/model';
import {SerialWiring, wiringBoards} from '../control-slots/wiring-diagram';
import type {Options, Payload, View} from './model';

const {h, render, Component} = window.preact;
const messages = {
  'no-output': ['串口已连接，尚未收到数据', '先确认板卡已供电、选对了日志串口。板卡空闲时也可能没有输出。'],
  'reset-silent': ['复位请求已确认，串口仍无输出', '若板卡确已重启，可能是 TX/RX 接反或接触不良。请断电后核对接线。'],
  'no-response': ['命令发出后未收到数据', '此前有输出。若命令应有回显，请检查转串口 TX → 板端 RX。命令可能仍在运行，请勿重复发送。'],
  garbled: ['串口持续收到乱码', '请核对两端波特率和 GND。编码不匹配或二进制传输也可能显示乱码。'],
};
type Hint = keyof typeof messages;

// Unknown boards get a choice, never a pinout inferred from a label or chip.
function modelOf(model?: string): WiringBoard | undefined {
  const name = model?.trim().toLowerCase().replace(/\s+/g, ' ') || '';
  if (/^(?:spacemit )?(?:k1(?:-x)? )?muse[- ]?pi[- ]?pro(?: board)?$/.test(name)) return 'muse-pi-pro';
  if (/^(?:spacemit )?(?:k3 )?pico[- ]?itx(?: board)?$/.test(name)) return 'pico';
  if (/^(?:spacemit )?(?:k3 )?com260(?: ifx| kit)?$/.test(name)) return 'com260';
}

interface Props {hint: Hint; model?: WiringBoard; empty: boolean; dismiss(): void}
class WiringNotice extends Component<Props, {open: boolean; choice?: WiringBoard}> {
  state = {open:this.props.empty};
  render({hint, model, empty, dismiss}: Props, {open, choice}: {open:boolean; choice?:WiringBoard}) {
    const [title, detail] = messages[hint];
    const board = choice ?? model;
    return h('section', {className:'uart-advice', 'data-hint':hint, 'data-empty':empty, 'data-open':open},
      h('div', {className:'uart-advice-head'},
        h('strong', {role:'status'}, title),
        !empty && h('button', {type:'button', 'aria-expanded':open, onClick:() => this.setState({open:!open})},
          open ? '收起' : '查看接线'),
        h('button', {type:'button', className:'uart-dismiss', 'aria-label':'关闭接线提示', onClick:dismiss}, '×')),
      h('p', null, detail),
      open && h('div', {className:'uart-guide'},
        !board && h('p', {className:'uart-pinout'}, '板端 TX → 转串口 RX　板端 RX → 转串口 TX　GND ↔ GND'),
        h('div', {className:'uart-models', role:'group', 'aria-label':'接线图板型'},
          h('span', null, '串口接线图'),
          (Object.keys(wiringBoards) as WiringBoard[]).map(id =>
            h('button', {type:'button', key:id, 'aria-pressed':board === id,
              onClick:() => this.setState({choice:id})}, wiringBoards[id]))),
        board && h('div', {className:'wiring-board-illustrated'}, h(SerialWiring, {board}))));
  }
}

// Only the accepted device list supplies evidence. A packet from the active
// terminal confirms visibility and invalidates a late silence report at once.
export function serialWiring(host: HTMLElement, boardFor: Options['board']) {
  let ready = false, connected = false, off = -1, shown = '', dismissed = '';
  function hide() {
    if (shown) render(null, host);
    shown = '';
  }
  function update(ctx?: View | null) {
    if (!ready || !connected || !ctx?.connectionId || ctx.serialReplaced || ctx.registryDegraded ||
        ctx.sid !== 'serial' || ctx.kind !== 'serial') return hide();
    const board = boardFor(ctx.key);
    const health = board?.serial_health;
    const hint = health?.wiring_hint as Hint;
    if (!board?.alive || board.connection_id !== ctx.connectionId || board.registry_degraded ||
        board.controller || board.capture_paused || board.serial_conflict || board.busy ||
        board.flash_connected || board.flash_mode_current || board.usb_wiring?.flash?.current ||
        typeof hint !== 'string' || !Object.prototype.hasOwnProperty.call(messages, hint) ||
        typeof health?.wiring_off !== 'number' || !Number.isSafeInteger(health.wiring_off) || health.wiring_off < 0 ||
        (hint === 'garbled' ? off < health.wiring_off : off !== health.wiring_off)) return hide();
    const id = JSON.stringify([ctx.connectionId, hint, hint === 'garbled' ? null : off]);
    if (dismissed === id) return hide();
    if (shown === id) return;
    shown = id;
    render(h(WiringNotice, {key:id, hint, empty:off === 0, model:modelOf(board.info?.model),
      dismiss:() => { if (shown === id) { dismissed = id; hide(); } }}), host);
  }
  return {
    directory(ctx: View | null, available: boolean) {
      ready = available;
      update(ctx);
    },
    packet(ctx: View, packet: Payload) {
      if (ctx.sid !== 'serial') return;
      const ok = packet.alive === true && !packet.serial_conflict && !packet.registry_degraded &&
        !packet.terminal_state?.internal_output && packet.terminal_state?.phase !== 'application' &&
        !packet.terminal_state?.error && typeof packet.off === 'number' && Number.isSafeInteger(packet.off) && packet.off >= 0;
      const changed = connected !== ok || off !== packet.off;
      connected = ok;
      off = packet.off ?? -1;
      if (changed) update(ctx);
    },
    stop() {
      connected = false;
      off = -1;
      hide();
    }
  };
}
