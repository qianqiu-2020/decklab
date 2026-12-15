const {h, Fragment} = window.preact;

const librarySources = [
  {id:'local', label:'本地用例'},
  {id:'team', label:'TitanX 团队用例'},
  {id:'visual', label:'图形用例'},
] as const;
export type LibrarySource = typeof librarySources[number]['id'];
export interface BoardCaption {key: string; serial: string; label?: string}
interface LibraryProps {
  source: LibrarySource;
  board: BoardCaption | undefined;
  scoped: boolean;
  select(source: LibrarySource): void;
  openTitanX(): void;
  close(): void;
}
function LocalCasePanel({hidden}: {hidden: boolean}) {
  return h('div', {id:'board-tests-local', hidden},
    h('div', {id:'board-tests-local-controls'}),
    h('section', {id:'board-tests-definition', class:'board-tests-definition', hidden:true,
      'aria-labelledby':'board-tests-definition-title'}),
    h('section', {id:'board-tests-runs', class:'board-tests-runs', hidden:true, 'aria-label':'运行记录'},
      h('div', {id:'board-tests-local-history'}),
      h('div', {id:'board-tests-result'}),
      h('div', {class:'board-tests-detail'},
        h('div', {class:'board-tests-rounds'},
          h('div', {id:'board-tests-local-jump'}),
          h('ul', {id:'board-tests-rounds', 'aria-label':'轮次结果'})),
        h('section', {id:'board-tests-inspector', class:'board-tests-inspector',
          'aria-labelledby':'board-tests-log-title'}))));
}

function TeamCasePanel({hidden}: {hidden: boolean}) {
  return h('section', {id:'board-tests-team', hidden},
    h('div', {id:'board-tests-team-controls'}),
    h('div', {id:'board-tests-personal-logs'}),
    h('div', {class:'team-browser'},
      h('section', {class:'team-results', 'aria-label':'用例列表'}, h('div', {id:'board-tests-team-results'})),
      h('section', {class:'team-inspector', 'aria-label':'用例详情'}, h('div', {id:'board-tests-team-case'}))));
}

function VisualCasePanel({hidden}: {hidden: boolean}) {
  return h('section', {id:'board-tests-visual', hidden},
    h('div', {id:'board-tests-visual-launch'}),
    h('div', {id:'board-tests-visual-management'}),
    h('div', {id:'board-tests-visual-details'}),
    h('div', {id:'board-tests-visual-editor-host'}),
    h('div', {id:'board-tests-visual-history-host'}),
    h('div', {id:'board-tests-visual-feedback'}),
    h('ul', {id:'board-tests-visual-results', class:'board-tests-team-list'}));
}

export function CaseLibrary({source, board, scoped, select, openTitanX, close}: LibraryProps) {
  const icon = (name: string) => h('svg', {class:'icon', 'aria-hidden':'true'},
    h('use', {href:'/static/icons.svg#i-' + name}));
  // Keep every panel mounted so its nested rendering roots survive tab changes.
  return h(Fragment, null,
    h('header', {class:'board-tests-head'},
      h('div', null, h('h2', {id:'board-tests-title'}, '用例库'),
        h('small', {id:'board-tests-board', 'data-i18n-ignore':''}, board && (board.label || board.key) + ' · SN ' + board.serial)),
      h('button', {id:'board-tests-close', type:'button', class:'icon-button', 'aria-label':'关闭', title:'关闭',
        onClick:close}, icon('close'))),
    h('div', {class:'board-tests-body'},
      h('div', {class:'case-toolbar'},
        h('div', {class:'board-tests-sources is-tabs', role:'group', 'aria-label':'用例来源'},
          librarySources.map(({id, label}) => h('button', {key:id, id:'board-tests-' + id + '-tab',
            type:'button', 'aria-pressed':source === id, 'aria-controls':'board-tests-' + id,
            onClick:() => select(id)}, label))),
        h('button', {id:'titanx-setup-open', type:'button', hidden:scoped || source !== 'team', onClick:openTitanX},
          icon('settings'), '工位接入')),
      h(LocalCasePanel, {hidden:source !== 'local'}),
      h(TeamCasePanel, {hidden:source !== 'team'}),
      h(VisualCasePanel, {hidden:source !== 'visual'})));
}
