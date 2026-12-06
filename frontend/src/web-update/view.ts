// The update views render a snapshot and send actions back to the controller.
namespace deckLabUpdateView {
  export type Component = 'web' | 'web-rollback' | 'package';
  export interface WebCandidate {version: string; size: number; can_install: boolean}
  interface PackageOffer {version: string; url: string; windows: boolean; local: boolean}
  export type Notes = {text: string} | {html: string};
  export interface Offer {status: string; notes?: Notes; web?: WebCandidate; webStatus?: string; pkg?: PackageOffer}
  interface DialogProps {
    offer: Offer;
    rollbackVersion?: string;
    rollbackBusy: boolean;
    busy: boolean;
    hidePackage: boolean;
    hideWeb: boolean;
    installStatus: string;
    following: boolean;
    close(): void;
    check(): void;
    start(component: Component): void;
    copy(command: string): void;
  }

  export function UpdateDialog({offer, rollbackVersion, rollbackBusy, busy, hidePackage, hideWeb, installStatus, following, close, check, start, copy}: DialogProps) {
    const {h, Fragment} = window.preact;
    const {notes, web, webStatus, pkg} = offer;
    const command = pkg && !pkg.windows ? 'sudo decklab-update ' + pkg.version : '';
    const manualCommand = !!command && !pkg?.local;
    const instructions = !pkg ? '' : pkg.local ? '下载安装后，DeckLab 会自动重新启动。' : pkg.windows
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
      h('section', {id:'update-web', className:'update-web', 'aria-label':'网页组件更新', hidden:!web && !webStatus},
        h('div', {id:'update-web-summary'}, web && h('p', null, h('strong', null, '网页组件'), ' ',
          h('span', {'data-i18n-ignore':''}, 'v' + web.version + ' · ' + window.DeckLabUI.formatBytes(web.size)))),
        webStatus && h('p', {id:'update-web-status'}, webStatus),
        h('p', {hidden:!web}, '网页更新期间，板卡任务继续运行。'),
        h('div', {className:'agent-share-actions', hidden:!web}, h('button', {id:'update-open-web', className:'pri', type:'button',
          disabled:busy, hidden:!web || hideWeb, onClick:() => start('web')}, '仅更新网页'))),
      h('section', {id:'update-rollback', className:'update-web', 'aria-label':'网页回滚', hidden:!rollbackVersion},
        h('p', {id:'update-rollback-target'}, '恢复到网页版本', ' ',
          h('strong', {'data-i18n-ignore':''}, rollbackVersion && 'v' + rollbackVersion)),
        h('p', {id:'update-rollback-continuity'}, '回滚网页期间，板卡任务继续运行。'),
        h('div', {className:'agent-share-actions'}, h('button', {id:'update-rollback-web', type:'button',
          disabled:rollbackBusy, 'aria-describedby':'update-rollback-target update-rollback-continuity',
          onClick:() => start('web-rollback')}, '回滚网页'))),
      h('section', {id:'update-install', hidden:!pkg},
        h('p', null, '请先结束正在运行的板卡任务，再在运行 DeckLab 的控制机上安装。'),
        h('p', {id:'update-instructions'}, instructions),
        h('p', {id:'update-command-row', hidden:!manualCommand}, h('code', {id:'update-command', 'data-i18n-ignore':''}, command)),
        h('div', {className:'agent-share-actions'},
          h('button', {id:'update-open-installer', className:'pri', type:'button', disabled:busy,
            hidden:!pkg?.local || hidePackage, onClick:() => start('package')}, '立即更新'),
          h('button', {id:'update-copy', type:'button', hidden:!manualCommand, onClick:() => copy(command)}, '复制安装命令'),
          h('a', {id:'update-download', href:pkg?.url, rel:'noopener noreferrer'}, '下载安装包'))),
      h('p', {id:'update-install-status', role:'status', hidden:!installStatus}, installStatus),
      h('div', {className:'agent-share-actions'}, h('button', {id:'update-check', type:'button', disabled:busy && !following, onClick:check},
        following ? '检查进度' : '检查更新')));
  }

  export function RefreshNotice({label, version, reload}: {label: string; version: string; reload(): void}) {
    const {h, Fragment} = window.preact;
    return h(Fragment, null,
      h('span', {role:'status'}, h('span', {id:'web-refresh-label'}, label), ' ',
        h('span', {id:'web-refresh-version', 'data-i18n-ignore':''}, version)),
      h('button', {id:'web-refresh-page', type:'button', onClick:reload}, '刷新页面'));
  }
}
