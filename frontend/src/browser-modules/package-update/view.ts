// The update views render a snapshot and send actions back to the controller.
import type {Offer} from './model';

interface DialogProps {
  offer: Offer;
  busy: boolean;
  hidePackage: boolean;
  installStatus: string;
  following: boolean;
  prepared: boolean;
  reviewBlockingTask?(): void;
  close(): void;
  check(): void;
  start(prepare: boolean): void;
  copy(command: string): void;
}

export function UpdateDialog({offer, busy, hidePackage, installStatus,
  following, prepared, reviewBlockingTask, close, check, start, copy}: DialogProps) {
  const {h, Fragment} = window.preact;
  const {notes, pkg} = offer;
  const command = pkg && !pkg.windows ? 'sudo decklab-update ' + pkg.version : '';
  const manualCommand = !!command && !pkg?.local;
  const instructions = !pkg ? '' : pkg.prepare ? '点“仅准备更新”可先下载并校验安装包，现有连接可继续使用。'
    : pkg.local ? '下载安装后，DeckLab 会自动重新启动。' : pkg.windows
    ? '在运行 DeckLab 的 Windows 控制机下载，从浏览器的下载列表打开安装包。'
    : '在控制机终端运行下方命令，校验安装包后会升级现有 Debian 包。';
  const notesProps = {id:'update-notes-body', className:'device-agent-markdown', 'data-i18n-ignore':''};
  return h(Fragment, null,
    h('div', {className:'agent-share-head'},
      h('strong', {id:'update-title'}, 'DeckLab 更新'), h('button', {id:'update-close', type:'button', onClick:close}, '关闭')),
    h('p', {id:'update-status', role:'status'}, offer.status),
    h('section', {id:'update-notes', className:'update-notes', 'aria-labelledby':'update-notes-title', hidden:!notes},
      h('h3', {id:'update-notes-title'}, '发布说明'),
      notes && 'html' in notes ? h('div', {...notesProps, dangerouslySetInnerHTML:{__html:notes.html}})
        : h('div', notesProps, notes?.text)),
    h('section', {id:'update-install', hidden:!pkg},
      h('p', null, pkg?.prepare ? '安装前请等任务、SSH、ADB 和远程桌面会话结束。重启时连接可能短暂中断。'
        : '请先结束正在运行的板卡任务，再在运行 DeckLab 的控制机上安装。'),
      h('p', {id:'update-instructions', hidden:prepared && !!pkg?.prepare}, instructions),
      h('p', {id:'update-command-row', hidden:!manualCommand}, h('code', {id:'update-command', 'data-i18n-ignore':''}, command)),
      h('div', {className:'agent-share-actions'},
        h('button', {id:'update-open-installer', className:'pri', type:'button', disabled:busy,
          hidden:!pkg?.local || hidePackage, onClick:() => start(false)}, '立即更新'),
        h('button', {id:'update-prepare', type:'button', disabled:busy || prepared,
          hidden:!pkg?.prepare || hidePackage || prepared, onClick:() => start(true)}, '仅准备更新'),
        h('button', {id:'update-copy', type:'button', hidden:!manualCommand, onClick:() => copy(command)}, '复制安装命令'),
        h('a', {id:'update-download', href:pkg?.url, rel:'noopener noreferrer'}, '下载安装包'))),
    h('p', {id:'update-install-status', role:'status', hidden:!installStatus}, installStatus),
    h('div', {className:'agent-share-actions'}, reviewBlockingTask && h('button', {id:'update-review-blocking-task',
      type:'button', onClick:reviewBlockingTask}, '任务详情'),
      h('button', {id:'update-check', type:'button', disabled:busy && !following, onClick:check},
      following ? '检查进度' : '检查更新')));
}

export function RefreshNotice({label, version, reload}: {label: string; version: string; reload(): void}) {
  const {h, Fragment} = window.preact;
  return h(Fragment, null,
    h('span', {role:'status'}, h('span', {id:'web-refresh-label'}, label), ' ',
      h('span', {id:'web-refresh-version', 'data-i18n-ignore':''}, version)),
    h('button', {id:'web-refresh-page', type:'button', onClick:reload}, '刷新页面'));
}
