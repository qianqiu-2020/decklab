import {createClient, taskError, taskRequestId} from '../tasks/client';
import {phaseLabel} from '../tasks/presentation';
import {loginSelector} from '../diagnostics/serial-login';
import type {Task} from '../tasks/model';
import type {Board} from './model';

interface Options {
  button: HTMLElement;
  dialog: HTMLDialogElement;
  directory: {visible(): Board[]; find(key: string): Board | undefined; degraded(): boolean};
  fetch: typeof window.fetch;
  details(id: string): void;
  finished(): void;
}

type Port = Required<Pick<Board, 'key' | 'dev' | 'connection_id' | 'serial'>>;
interface Selection {
  single?: boolean;
  onFinished?: () => void;
}
export type SerialIdentify = Pick<ReturnType<typeof mountSerialIdentify>, 'allowed' | 'open'>;
interface Row {
  port: Port;
  name: string;
  selected: boolean;
  status?: string;
  detail?: string;
  taskId?: string;
  loginOS?: string;
}

// A batch is a bounded queue of ordinary UART identifications. The collector
// owns each reservation and receipt, including when the pending key changes.
export function mountSerialIdentify({button, dialog, directory, fetch, details, finished}: Options) {
  const {h, Fragment, render} = window.preact;
  const t = window.DeckLabI18n?.translate || ((text: string) => text);
  const raw = {'data-i18n-ignore':''};
  const client = createClient(fetch);
  let allowed = false, running = false, stopped = false, choosing = true;
  let selection: Selection = {};
  let single = false;
  let rows: Row[] = [];

  function blocked({port}: Row) {
    const board = directory.find(port.key);
    if (directory.degraded() || board?.registry_degraded) return '注册库响应慢，暂时无法写入，请等待恢复';
    if (!board?.alive || board.controller || board.dev !== port.dev ||
        board.connection_id !== port.connection_id || (board.serial || '') !== port.serial) return '串口连接已变化';
    if (board.busy || board.input_owner || board.capture_paused) return '串口已占用或暂停采集';
    if (board.management_mode === 'port') return '接口模式不识别板号';
    if (board.probe_mode && board.probe_mode !== 'linux') return '仅支持标准 Linux 探测';
    return '';
  }

  function choose() {
    if (running) return;
    single = !!selection.single;
    choosing = true;
    rows = [];
    for (const board of directory.visible()) {
      const {key, dev, connection_id, controller, alive, serial} = board;
      if (!alive || !dev || controller || !key || !connection_id || board.management_mode === 'port') continue;
      rows.push({port:{key, dev, connection_id, serial:serial || ''}, selected:false,
        name:board.port_alias || board.attachment_label || (serial ? board.label || serial : '')});
    }
    draw();
  }

  async function identify(row: Row) {
    const reason = blocked(row);
    if (reason) {
      row.status = '已跳过';
      row.detail = reason;
      return;
    }
    row.status = '正在识别';
    draw();
    const request = taskRequestId();
    const port = row.port;
    const matches = (task: Task) => {
      const target = task.targets?.[0];
      return task.targets?.length === 1 && target?.connection_id === port.connection_id &&
        (!port.serial || !task.result?.serial || task.result.serial === port.serial) &&
        (!target.resolved_serial || !task.result?.serial || task.result.serial === target.resolved_serial);
    };
    try {
      const result = await client.start<Task>({
        kind:'identify', actor:'web', request_id:request, key:port.key, serial:port.serial, connection_id:port.connection_id,
        ...(row.loginOS && {login_os:row.loginOS}),
      }, task => {
        if (!matches(task) || task.kind !== 'identify' || task.request_id !== request) {
          throw new Error('任务回执与原请求不匹配。');
        }
        row.taskId = task.id;
        row.detail = phaseLabel(task.progress?.phase, task.kind);
        draw();
      }, port, {query:new URLSearchParams({connection_id:port.connection_id}), matches, requireMatchingSubmission:true},
        () => allowed && rows.includes(row));
      if (typeof result?.serial === 'string' && result.serial.trim() && result.identified !== false && result.ok !== false) {
        row.status = '识别成功';
        row.detail = result.serial;
      } else {
        row.status = '未确认板号';
        row.detail = undefined;
      }
    } catch (error) {
      const failure = taskError(error);
      if (failure.submissionUnknown || (!failure.task && (row.taskId || failure.permanent))) {
        row.status = '结果未知，请按原请求编号核对';
        row.detail = request;
      } else {
        row.status = '识别失败';
        row.detail = failure.message;
      }
    }
  }

  async function start() {
    if (!allowed || !choosing || running) return;
    const queue = rows.filter(row => row.selected);
    if (!queue.length || (single && queue.length !== 1)) return;
    const {onFinished} = selection;
    rows = queue;
    choosing = stopped = false;
    running = true;
    let next = 0;
    async function worker() {
      while (!stopped && next < queue.length) {
        await identify(queue[next++]);
        draw();
      }
    }
    await Promise.all(Array.from({length:Math.min(queue.length, 4)}, worker));
    running = false;
    draw();
    finished();
    if (allowed && rows === queue) onFinished?.();
  }

  function stopQueue() {
    stopped = true;
    for (const row of rows) {
      if (!row.status) row.status = '已跳过';
    }
    draw();
  }

  function draw() {
    if (!allowed) return;
    const entries = rows.map(row => {
      const reason = choosing ? blocked(row) : '';
      if (reason) row.selected = false;
      return h('li', {key:row.port.connection_id},
        h('label', null, choosing && h('input', {type:single ? 'radio' : 'checkbox',
          name:single ? 'serial-identify-port' : undefined, checked:row.selected, disabled:!!reason,
          onChange:event => {
            if (single) for (const other of rows) other.selected = false;
            row.selected = event.currentTarget.checked;
            draw();
          }}),
          h('span', raw, h('strong', null, row.port.dev), row.name && h('small', null, row.name))),
        h('div', {class:'serial-identify-status', 'data-tone':row.status === '识别成功' ? 'ok' :
          row.status === '识别失败' || row.status === '未确认板号' ? 'error' : undefined},
          t(choosing ? reason || (row.port.serial ? '已识别' : '待识别') : row.status || '等待执行'),
          row.detail && h('small', raw, row.status === '识别成功' ? 'SN ' + row.detail :
            row.status === '已跳过' || row.status === '正在识别' ? t(row.detail) : row.detail)),
        choosing && !reason && row.selected && loginSelector(row.port.dev + ' ' + t('本次登录系统'), row.loginOS || '', value => {
          row.loginOS = value;
          draw();
        }),
        row.taskId && h('button', {type:'button', onClick:() => details(row.taskId!)}, t('任务详情')));
    });
    const selected = rows.filter(row => row.selected).length;
    const pending = choosing ? rows.filter(row => !row.port.serial && !blocked(row)) : [];
    const done = rows.filter(row => row.status && row.status !== '正在识别').length;
    const queued = rows.some(row => !row.status);
    render(h(Fragment, null,
      h('header', {class:'board-tests-head'},
        h('div', null, h('h2', {id:'serial-identify-title'}, t(single ? '识别串口' : '批量识别串口')),
          h('small', null, t('无需控制器或刷机 USB，不复位板卡。会发送探测命令并尝试登录，请只选择开发板串口。'))),
        h('button', {type:'button', onClick:() => dialog.close()}, t('关闭'))),
      h('div', {class:'board-tests-body'},
        choosing && h('div', {class:'serial-identify-actions'},
          !single && h('button', {type:'button', disabled:!pending.length, onClick:() => {
            for (const row of rows) row.selected = pending.includes(row);
            draw();
          }}, t('选择全部待识别串口')),
          h('button', {type:'button', disabled:!selected, onClick:() => {
            for (const row of rows) row.selected = false;
            draw();
          }}, t('清空选择')),
          h('button', {type:'button', onClick:choose}, t('刷新'))),
        entries.length ? h('ul', null, entries) : h('p', null, t('当前筛选范围内没有在线开发板串口。'))),
      h('footer', {class:'serial-identify-actions'},
        h('span', {role:'status'}, t(choosing ? '已选择' : '已结束'), ' ', choosing ? selected : done, ' / ', rows.length),
        choosing ? h('button', {type:'button', class:'pri', disabled:!selected, onClick:start}, t('开始识别'))
          : running ? h('button', {type:'button', disabled:!queued, onClick:stopQueue},
            t(queued ? '停止排队' : '等待已提交的任务结束'))
          : h('button', {type:'button', onClick:choose}, t('重新选择')))), dialog);
  }

  function open(options: Selection = {}) {
    if (!allowed || dialog.open) return;
    // Keep an in-flight or completed receipt visible. New selection rules
    // apply only when the user is actually choosing ports again.
    selection = options;
    if (choosing) choose(); else draw();
    dialog.showModal();
  }
  dialog.addEventListener('close', () => { selection = {}; });
  button.addEventListener('click', () => open());
  window.addEventListener('decklab-language-change', () => { if (dialog.open) draw(); });
  return {
    allowed:() => allowed,
    open,
    authorize(value: boolean) {
      allowed = value;
      button.hidden = !value;
      if (!value) {
        stopped = choosing = true;
        rows = [];
        if (dialog.open) dialog.close();
        render(null, dialog);
      }
    },
    refresh() { if (dialog.open && choosing) draw(); },
  };
}
