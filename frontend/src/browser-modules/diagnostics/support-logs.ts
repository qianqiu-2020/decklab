import type {ArchiveFile} from '../archives/catalog';
import type {Board} from '../device-directory/model';
import {boardSerials, historyTitle} from '../flashing/evidence/history-label';
import {translate} from './report-model';

export interface SupportLogs {
  task_id?: string;
  serial?: string;
  connection_id?: string;
  file?: string;
}

type Read = <T>(url: string) => Promise<T>;
interface Catalog {serial?:string; archive_connection?:string; files?:ArchiveFile[]}
const {h} = window.preact;

// The owner selects original IDs. Keep the chooser out of both copyable
// reports. Only a task with a single bound board can suggest a time window.
export class SupportPicker {
  tasks: FlashTaskReceipt[] = [];
  devices: Board[] = [];
  files: ArchiveFile[] = [];
  task?: FlashTaskReceipt;
  source = '';
  file = '';
  loadingTasks = false;
  more = false;
  tasksError = '';
  serialNote = '';
  private offset = 0;
  private revision = 0;

  constructor(private read:Read, private update:() => void, readonly size:(bytes:number) => string) {}

  async loadDevices() {
    try {
      const response = await this.read<{devices:Board[]}>('/api/devices');
      this.devices = response.devices.filter(b => !b.controller && (b.serial || b.connection_id));
    } catch (_) {
      this.serialNote = '无法读取设备列表';
    }
    this.update();
  }

  async loadTasks() {
    if (this.loadingTasks) return;
    this.loadingTasks = true;
    this.tasksError = '';
    this.update();
    try {
      const {tasks} = await this.read<{tasks:FlashTaskReceipt[]}>('/api/tasks?category=flashing&limit=11&offset=' + this.offset);
      this.more = tasks.length > 10;
      this.offset += 10;
      for (const task of tasks.slice(0, 10)) {
        if (!this.tasks.some(t => t.id === task.id)) this.tasks.push(task);
      }
    } catch (_) {
      this.tasksError = '无法读取刷机记录';
    } finally {
      this.loadingTasks = false;
      this.update();
    }
  }

  get taskSerial() {
    return this.task?.board_targets?.length === 1 ? boardSerials(this.task) : '';
  }

  get device() { return this.source.startsWith('device-') ? this.devices[Number(this.source.slice(7))] : undefined; }

  get selection(): SupportLogs | undefined {
    const task_id = this.task?.id;
    if (!this.source) return task_id ? {task_id} : undefined;
    if (this.source === 'task') return this.taskSerial ? {task_id, serial:this.taskSerial} : undefined;
    const b = this.device;
    if (!b || !this.file || !this.files.some(f => f.name === this.file)) return;
    return b.serial ? {task_id, serial:b.serial, file:this.file} : {task_id, connection_id:b.connection_id, file:this.file};
  }

  selectTask(id:string) {
    this.task = this.tasks.find(t => t.id === id);
    // Never keep another board's archive selected when the flash task changes.
    void this.selectSource('');
  }

  async selectSource(source:string) {
    const request = ++this.revision;
    this.source = source;
    this.file = '';
    this.files = [];
    this.serialNote = '';
    const b = this.device;
    if (!b) { this.update(); return; }
    this.serialNote = '正在读取串口归档…';
    this.update();
    const query = new URLSearchParams({key:b.key});
    if (b.serial) query.set('serial', b.serial);
    else query.set('connection_id', b.connection_id!);
    try {
      const page = await this.read<Catalog>('/api/logs?' + query);
      if (request !== this.revision) return;
      if (b.serial ? page.serial !== b.serial : page.serial || page.archive_connection !== b.connection_id) throw new Error();
      this.files = (page.files || []).filter(f => f.kind === 'serial' && f.size > 0 &&
        /^(?:[0-9a-f]{12}(?:[0-9a-f]{12})?-)*serial-(?:[a-zA-Z0-9_.-]+-)?[0-9]{8}\.log$/.test(f.name));
      this.serialNote = this.files.length ? '' : '没有可分享的串口归档';
    } catch (_) {
      if (request === this.revision) this.serialNote = '无法读取串口归档，请核对连接。';
    } finally {
      if (request === this.revision) this.update();
    }
  }
}

export function SupportLogChoices({picker:p, disabled, redraw}: {picker:SupportPicker; disabled?:boolean; redraw:()=>void}) {
  const change = (select:(value:string) => void) => (e:Event) => select((e.currentTarget as HTMLSelectElement).value);
  const option = (id:string, text:string) => h('option', {value:id, key:id, 'data-i18n-ignore':''}, text);
  return h('div', {className:'diagnostics-log-choices'},
    h('label', null, '刷机日志',
      h('select', {id:'diagnostics-support-task', disabled, value:p.task?.id || '', onChange:change(id => p.selectTask(id))},
        option('', translate(p.loadingTasks && !p.tasks.length ? '正在读取刷机记录…' : '不附带')),
        p.tasks.map(t => option(t.id, [historyTitle(t, translate), t.id, t.error?.match(/诊断 ([a-f0-9]{12})/)?.[1]].filter(Boolean).join(' · '))))),
    p.tasksError && h('p', null, p.tasksError),
    (p.more || p.tasksError) && h('button', {type:'button', id:'diagnostics-support-more', disabled:disabled || p.loadingTasks,
      onClick:() => void p.loadTasks()}, p.tasksError ? '重试' : '更多刷机记录'),
    h('label', null, '串口日志',
      h('select', {id:'diagnostics-support-source', disabled, value:p.source, onChange:change(value => void p.selectSource(value))},
        option('', translate('不附带')),
        p.taskSerial && option('task', translate('整个刷机任务时段') + ' · ' + p.taskSerial),
        p.devices.map((b,i) => option('device-' + i, [translate('选择归档'), b.label || b.key, b.serial || b.dev, !b.serial && b.connection_id].filter(Boolean).join(' · '))))),
    p.serialNote && h('p', null, p.serialNote),
    p.files.length > 0 && h('label', null, '归档文件',
      h('select', {id:'diagnostics-support-file', disabled, value:p.file, onChange:change(value => { p.file = value; redraw(); })},
        option('', translate('请选择')), p.files.map(f => option(f.name, [f.name, f.alias, p.size(f.size)].filter(Boolean).join(' · '))))),
    p.device && p.task && h('p', null, '将分享所选文件的完整内容，可能包含其他任务。请核对串口与板卡。'),
    h('p', null, '串口截至创建链接时。日志可能含敏感信息，仅分享给可信同事。'));
}
