// The update views render a snapshot and send actions back to the controller.
import {manualMacInstall, translate, type Offer} from './model';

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

const categories = new Map([
  ['Added', '新增'], ['Changed', '改进'], ['Fixed', '修复'], ['Deprecated', '弃用'],
  ['Removed', '移除'], ['Security', '安全'], ['实板验证', '验证'],
]);

// Render the changelog as text. Repository-relative links point into the
// source tree, not the workbench, and must not trigger requests from here.
function changes(notes: string) {
  const rows: {kind: string; text: string}[] = [];
  let kind = '', paragraph = false;
  const body = notes.replace(/^## Install DeckLab\s+[\s\S]*?(?=^### )/m, '');
  for (let line of body.split('\n')) {
    line = line.trim();
    if (!line) { paragraph = false; continue; }
    if (line.startsWith('### ')) {
      kind = categories.get(line.slice(4)) || line.slice(4);
      paragraph = false;
      continue;
    }
    const item = /^[-*] /.test(line);
    const text = line.replace(/^[-*] /, '').replace(/!?\[([^\]\n]*)\]\([^\s)]+\)/g, '$1')
      .replace(/`([^`]+)`/g, '$1').replace(/\*\*([^*]+)\*\*/g, '$1');
    if (!item && paragraph) rows[rows.length - 1].text += ' ' + text;
    else rows.push({kind, text});
    paragraph = true;
  }
  return rows;
}

function ReleaseHistory({history}: {history: NonNullable<Offer['history']>}) {
  const {h, Fragment} = window.preact;
  const release = ({version, notes, date}: typeof history[number]) =>
    h('article', {className:'update-release', key:version},
      h('h3', null, 'v' + version, date && h('time', {dateTime:date}, date)),
      h('ul', null, changes(notes).map(({kind, text}) =>
        h('li', null, kind && h('span', {className:'update-kind'}, translate(kind)), h('span', null, text)))));
  return h(Fragment, null, history.slice(0, 3).map(release),
    history.length > 3 && h('details', {id:'update-older'},
      h('summary', null, translate('还有 {count} 个更早的版本').replace('{count}', String(history.length - 3))),
      history.slice(3).map(release)));
}

export function UpdateDialog({offer, busy, hidePackage, installStatus,
  following, prepared, reviewBlockingTask, close, check, start, copy}: DialogProps) {
  const {h, Fragment} = window.preact;
  const {notes, history, installed} = offer;
  const count = history && history.length > 1 && !offer.partial && !offer.loadingHistory
    ? ' · ' + translate('共 {count} 个版本').replace('{count}', String(history.length)) : '';
  const pkg = hidePackage ? undefined : offer.pkg;
  const command = pkg?.platform === 'linux' ? 'sudo decklab-update ' + pkg.version : '';
  const manualCommand = !!command && !pkg?.local;
  const foreground = !hidePackage && offer.macForeground;
  const instructions = foreground ? '工位空闲后，在原启动终端按 Control-C 停止前台工位。若用过自定义数据目录，请先备份，图形安装器使用默认目录。然后打开新版 DMG，双击「安装 DeckLab」。'
    : !pkg ? '' : pkg.prepare ? '点“仅准备更新”可先下载并校验安装包，现有连接可继续使用。'
    : pkg.local ? '下载安装后，DeckLab 会自动重新启动。' : pkg.platform === 'darwin' ? manualMacInstall
    : pkg.platform === 'windows'
    ? '在运行 DeckLab 的 Windows 控制机下载，从浏览器的下载列表打开安装包。'
    : '在控制机终端运行下方命令，校验安装包后会升级现有 Debian 包。';
  const notesProps = {id:'update-notes-body', className:'device-agent-markdown', 'data-i18n-ignore':''};
  const title = installed ? translate('已更新到') + ' v' + installed : offer.availableVersion && !hidePackage
    ? translate('发现新版本') + ' v' + offer.availableVersion : 'DeckLab 更新';
  return h(Fragment, null,
    h('div', {className:'agent-share-head'},
      h('strong', {id:'update-title'}, title), h('button', {id:'update-close', type:'button', onClick:close}, '关闭')),
    h('p', {id:'update-status', role:'status'}, offer.status + count),
    h('section', {id:'update-notes', className:'update-notes', 'aria-label':translate('发布说明'),
      hidden:!notes && !history && !offer.partial && !offer.loadingHistory, tabIndex:0},
      !history && notes && h('h3', {id:'update-notes-title'}, '发布说明'),
      offer.loadingHistory && h('p', {role:'status'}, '正在读取其他版本的更新记录…'),
      offer.partial && h('p', {className:'update-partial'}, '部分版本的更新记录暂时无法获取。'),
      history ? h('div', {id:'update-notes-body', 'data-i18n-ignore':''}, h(ReleaseHistory, {history}))
        : notes && 'html' in notes ? h('div', {...notesProps, dangerouslySetInnerHTML:{__html:notes.html}})
        : h('div', notesProps, notes?.text)),
    h('section', {id:'update-install', hidden:!pkg && !foreground},
      offer.blocker && h('p', {id:'update-blocker'}, offer.blocker),
      !foreground && h('p', null, pkg?.prepare ? '安装前请等任务、SSH、ADB 和远程桌面会话结束。重启时连接可能短暂中断。'
        : '请先结束正在运行的板卡任务，再在运行 DeckLab 的控制机上安装。'),
      h('p', {id:'update-instructions', hidden:prepared && !!pkg?.prepare}, instructions),
      pkg?.platform === 'darwin' && pkg.local && h('p', null,
        '「立即更新」会同时更新工位和已安装的菜单栏应用。'),
      h('p', {id:'update-command-row', hidden:!manualCommand},
        h('code', {id:'update-command', 'data-i18n-ignore':''}, command),
        h('button', {id:'update-copy', type:'button', hidden:!manualCommand, onClick:() => copy(command)}, '复制安装命令'))),
    h('p', {id:'update-install-status', role:'status', hidden:!installStatus}, installStatus),
    h('div', {className:'agent-share-actions'},
      h('button', {id:'update-check', type:'button', hidden:!!installed, disabled:busy && !following, onClick:check},
        following ? '检查进度' : '检查更新'),
      reviewBlockingTask && h('button', {id:'update-review-blocking-task', type:'button', onClick:reviewBlockingTask}, '任务详情'),
      h('a', {id:'update-download', hidden:!pkg, href:pkg?.url, rel:'noopener noreferrer'}, '下载安装包'),
      h('button', {id:'update-prepare', type:'button', disabled:busy || prepared,
        hidden:!pkg?.prepare || prepared, onClick:() => start(true)}, '仅准备更新'),
      h('button', {id:'update-open-installer', className:'pri', type:'button', disabled:busy,
        hidden:!pkg?.local, onClick:() => start(false)}, '立即更新'),
      installed && h('button', {id:'update-dismiss', type:'button', className:'pri', onClick:close}, '知道了')));
}

export function RefreshNotice({label, version, reload}: {label: string; version: string; reload(): void}) {
  const {h, Fragment} = window.preact;
  return h(Fragment, null,
    h('span', {role:'status'}, h('span', {id:'web-refresh-label'}, label), ' ',
      h('span', {id:'web-refresh-version', 'data-i18n-ignore':''}, version)),
    h('button', {id:'web-refresh-page', type:'button', onClick:reload}, '刷新页面'));
}
