const {h, Fragment} = window.preact;

export interface TaskSummary {
  id: string;
  kind?: string;
  state: string;
  created?: number;
  targets?: {serial?: string; connection_id?: string}[];
  result?: {artifact?: {name:string}; download?: {name:string}; image?: {name:string}};
}

export interface ProgressRow {
  id: string;
  preparing: boolean;
  text: string;
  cancellable: boolean;
  cancelPending: boolean;
}

export interface DownloadIntent {
  url: string;
  name: string;
  request_id: string;
  actor: 'web';
}

interface DownloadReply<T> {task: T; request_id?: string}
interface Client {
  request<T>(path: string, payload?: object): Promise<T>;
}

export class UnconfirmedDownload extends Error {
  constructor(readonly requestId: string) {
    super('提交结果待核对，请点击「核对原下载任务」。请求编号 ' + requestId);
  }
}

const route = '/api/image-download';
function checked<T extends TaskSummary>(reply: DownloadReply<T>, requestId: string) {
  const task = reply.task, target = task?.targets?.[0];
  if (reply.request_id !== requestId || !task?.id || task.kind !== 'image-download' ||
      task.targets?.length !== 1 || target?.serial !== '' || target.connection_id !== 'image-downloads') {
    throw new Error('镜像下载回执与本次请求不符');
  }
  return task;
}

export async function lookupDownload<T extends TaskSummary>(client: Client, intent: DownloadIntent) {
  try {
    const receipt = await client.request<DownloadReply<T>>(route, {...intent, lookup_only:true});
    return checked(receipt, intent.request_id);
  } catch {
    throw new UnconfirmedDownload(intent.request_id);
  }
}

export async function submit<T extends TaskSummary>(client: Client, intent: DownloadIntent): Promise<T> {
  try {
    const receipt = await client.request<DownloadReply<T>>(route, intent);
    return checked(receipt, intent.request_id);
  } catch (error) {
    if (error instanceof Error && 'status' in error && typeof error.status === 'number'
        && error.status < 500 && error.status !== 408) throw error;
    return lookupDownload<T>(client, intent);
  }
}

const states: Record<string, string> = {queued:'等待执行', running:'执行中', completed:'已完成',
  failed:'失败', cancelled:'已取消', interrupted:'已中断'};

export function taskName(task: TaskSummary) {
  return task.result?.artifact?.name || task.result?.download?.name || task.result?.image?.name
    || (task.kind === 'image-download' ? '下载镜像' : '准备镜像');
}

function Details({id, open}: {id: string; open?: (id: string) => void}) {
  return open ? h('button', {type:'button', onClick:() => open(id)}, '任务详情') : null;
}

export function History({tasks, open}: {tasks: TaskSummary[]; open?: (id: string) => void}) {
  return h(Fragment, null, tasks.length ? tasks.map(task => h('div', {class:'activity-row', key:task.id},
    h('strong', {'data-i18n-ignore':''}, taskName(task)),
    h('span', null, states[task.state] || task.state),
    task.created && task.created > 0 ? h('time', null, new Date(task.created * 1000).toLocaleString()) : null,
    h(Details, {id:task.id, open}))) : '尚无镜像任务记录');
}

export function Progress({rows, cancel, open}: {
  rows: ProgressRow[];
  cancel(row: ProgressRow): void;
  open?: (id: string) => void;
}) {
  return h(Fragment, null, rows.map(row => h('div', {key:row.id}, h('span', null, row.text),
    row.cancellable && h('button', {type:'button', disabled:row.cancelPending, onClick:() => cancel(row)},
      row.preparing ? '取消准备' : '取消下载'),
    h(Details, {id:row.id, open}))));
}
