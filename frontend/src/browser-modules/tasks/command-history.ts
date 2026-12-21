import {active, createRequest, stateLabel, taskError} from './client';
import type {Task, TaskContext} from './model';
import {commandLeaseLabel} from './presentation';

interface Command extends Task {
  index: number;
  exit_code: number | null;
  cleanup_confirmed?: boolean;
  recovery_confirmed?: boolean;
}
interface Page {commands: Command[]; next_after: number; has_more: boolean}
interface History {
  id: string;
  originalConnection?: string;
  channel?: CommandChannel;
  generation?: number;
  name?: string;
  ctx: TaskContext;
  after: number;
  controller: AbortController;
  page?: Page;
  reading?: string;
  error?: string;
}
interface Options {
  fetch: typeof window.fetch;
  current: () => TaskContext | null;
  paint: () => void;
  open: (task: Task) => void;
}
const size = 10;
function sameLease(task: Task, view: History) {
  return task.lease_channel === view.channel && task.lease_generation === view.generation && task.session_name === view.name;
}
const lastPage = (task: Task) => Math.floor(Math.max(0, (task.result?.command_count || 0) - 1) / size) * size;
function transport(kind: string) {
  return kind === 'serial-command' ? '串口' : kind === 'ssh-command' ? 'SSH' : kind === 'adb-command' ? 'ADB' : '';
}

export function sessionSummary(task: Task) {
  const data = task.result || {};
  return [commandLeaseLabel(task), '共 ' + (data.command_count || 0) + ' 条命令', '成功 ' + (data.successful_commands || 0),
    data.failed_commands && '失败 ' + data.failed_commands, data.cancelled_commands && '取消 ' + data.cancelled_commands,
    data.unknown_commands && '结果未知 ' + data.unknown_commands, data.lease_state === 'released' && '已归还',
    data.lease_state === 'recovery' && '待确认恢复', data.lease_state === 'changed' && '预约已变化'].filter(Boolean).join(' · ');
}

function outcome(row: Command) {
  if (active(row)) return row.cancel_requested ? '已请求取消' : stateLabel(row.state);
  if (row.outcome === 'unknown') return '结果未知';
  if (row.outcome === 'not-issued') return '未下发';
  if (row.state === 'completed' && row.outcome === 'observed' && row.cleanup_confirmed === true && Number.isInteger(row.exit_code)) {
    return row.exit_code === 0 ? '成功' : '退出码 ' + row.exit_code;
  }
  return row.state === 'completed' ? '结果未知' : stateLabel(row.state);
}

// Only one bounded page is held in the drawer. Fetch command bodies and
// output on demand through the original, board-scoped receipt endpoint.
export function createCommandHistory(options: Options) {
  const {h} = window.preact, request = createRequest(options.fetch);
  let current: History | undefined;
  function reset() {
    current?.controller.abort();
    current = undefined;
  }
  function valid(view: History) {
    const ctx = options.current();
    return current === view && ctx?.key === view.ctx.key && ctx.serial === view.ctx.serial && ctx.connectionId === view.ctx.connectionId;
  }
  function query(ctx: TaskContext, id: string) {
    return new URLSearchParams({key:ctx.key, serial:ctx.serial || '', id});
  }
  async function load(task: Task, ctx: TaskContext, after: number) {
    reset();
    // History can belong to a previous attachment of this same board.
    // Pin the original session target separately from the live selection.
    const view: History = {id:task.id, originalConnection:task.targets?.[0]?.connection_id, channel:task.lease_channel,
      generation:task.lease_generation, name:task.session_name,
      ctx:{...ctx}, after, controller:new AbortController()};
    current = view;
    options.paint();
    const q = query(ctx, task.id);
    q.set('commands_after', String(after));
    q.set('commands_limit', String(size));
    try {
      const result = await request<{task: Task; command_page?: Page}>('/api/task?' + q, undefined, {signal:view.controller.signal});
      if (!valid(view)) return;
      const page = result.command_page;
      const total = result.task?.result?.command_count || 0;
      if (result.task?.id !== task.id || result.task.kind !== 'command-session' || !view.originalConnection
          || !sameLease(result.task, view)
          || task.targets?.length !== 1 || task.targets[0].serial !== ctx.serial
          || result.task.targets?.length !== 1 || result.task.targets[0].serial !== ctx.serial
          || result.task.targets[0].connection_id !== view.originalConnection || !Array.isArray(page?.commands)
          || total <= after || page.commands.length !== Math.min(size, total - after)
          || page.next_after !== after + page.commands.length || page.has_more !== (page.next_after < total)
          || page.commands.some((row, i) => row.index !== after + i + 1 || !row.id || !row.request_id || !transport(row.kind)
            || view.channel && row.kind !== view.channel + '-command')) {
        throw new Error('命令列表与会话不匹配');
      }
      view.page = page;
    } catch (err) {
      view.error = taskError(err).message;
    }
    if (valid(view)) options.paint();
  }
  async function open(view: History, row: Command) {
    if (!valid(view) || view.reading) return;
    view.reading = row.id;
    view.error = '';
    options.paint();
    try {
      const {task} = await request<{task: Task}>('/api/task?' + query(view.ctx, row.id), undefined, {signal:view.controller.signal});
      if (!valid(view)) return;
      if (task?.id !== row.id || task.kind !== row.kind || task.command_session_id !== view.id || task.command_index !== row.index
          || !sameLease(task, view)
          || task.request_id !== row.request_id || task.targets?.length !== 1 || task.targets[0].serial !== view.ctx.serial
          || task.targets[0].connection_id !== view.originalConnection) {
        throw new Error('命令回执与请求不匹配');
      }
      options.open(task);
    } catch (err) {
      view.error = taskError(err).message;
    } finally {
      view.reading = undefined;
      if (valid(view)) options.paint();
    }
  }
  function toggle(task: Task, ctx: TaskContext) {
    if (current?.id === task.id) {
      reset();
      options.paint();
    } else void load(task, ctx, lastPage(task));
  }
  function sync(tasks: Task[]) {
    const view = current;
    if (!view) return;
    const task = tasks.find(item => item.id === view.id);
    if (!task || !valid(view)) return reset();
    if (view.page && !view.reading && (view.page.commands.some(active)
        || !view.page.has_more && view.page.next_after < (task.result?.command_count || 0))) {
      void load(task, view.ctx, view.after);
    }
  }
  function render(task: Task) {
    const view = current;
    if (!view || view.id !== task.id || !valid(view)) return null;
    const {page, after} = view;
    const go = (next: number) => { if (valid(view)) void load(task, view.ctx, next); };
    return h('section', {className:'task-command-history', 'aria-label':'命令明细'},
      view.error && h('div', {role:'status'}, view.error, h('button', {type:'button', onClick:() => go(after)}, '刷新')),
      !page && !view.error && h('span', {role:'status'}, '正在读取命令…'),
      page && page.commands.map(row => h('div', {key:row.id, className:'command-row'},
        h('span', null, h('b', null, '#' + row.index + ' · ' + transport(row.kind)), ' · ', outcome(row),
          row.recovery_confirmed ? ' · 已确认停止' : !active(row) && row.cleanup_confirmed === false ? ' · 待确认恢复' : '',
          h('small', {className:'log-note'}, row.created && new Date(row.created * 1000).toLocaleString(), ' · ', row.request_id)),
        h('button', {type:'button', disabled:!!view.reading, onClick:() => void open(view, row)}, '查看回执'))),
      page && h('div', {className:'pager'},
        h('button', {type:'button', disabled:!after, onClick:() => go(Math.max(0, after - size))}, '上一页'),
        h('span', null, (after + 1) + '–' + page.next_after + ' / ' + task.result?.command_count),
        h('button', {type:'button', disabled:!page.has_more, onClick:() => go(page.next_after)}, '下一页'),
        h('button', {type:'button', disabled:!page.has_more, onClick:() => go(lastPage(task))}, '最新')));
  }
  return {toggle, sync, reset, render, expanded:(id: string) => current?.id === id};
}
