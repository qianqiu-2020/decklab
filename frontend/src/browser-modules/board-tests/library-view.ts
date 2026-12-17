import {icon} from './case-components';

const {h, Fragment} = window.preact;

const librarySources = [
  {id:'team', label:'TitanX 团队用例', icon:'share'},
  {id:'local', label:'本地用例与记录', icon:'terminal'},
  {id:'serial', label:'本地串口用例', icon:'terminal'},
  {id:'visual', label:'本地图形用例', icon:'device-desktop'},
] as const;
export type LibrarySource = typeof librarySources[number]['id'];
export interface BoardCaption {key: string; serial: string; label?: string}
interface LibraryProps {
  source: LibrarySource;
  board: BoardCaption | undefined;
  scoped: boolean;
  station?: boolean;
  results?: boolean;
  openResults?(): void;
  openStation?(): void;
  select(source: LibrarySource): void;
  openTitanX(): void;
  close(): void;
}
function LocalCasePanel({hidden}: {hidden: boolean}) {
  return h('section', {id:'board-tests-local', class:'case-split', hidden},
    h('aside', {id:'board-tests-local-list', class:'case-side', 'aria-label':'本地用例列表'}),
    h('section', {class:'case-work', 'aria-label':'本地用例详情'},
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
          'aria-labelledby':'board-tests-log-title'})))));
}

function TeamCasePanel({hidden}: {hidden: boolean}) {
  return h('section', {id:'board-tests-team', hidden},
    h('div', {id:'board-tests-personal-logs'}),
    h('div', {class:'case-split'},
      h('aside', {class:'case-side', 'aria-label':'团队用例列表'},
        h('div', {id:'board-tests-team-create'}),
        h('div', {id:'board-tests-team-controls'}), h('div', {id:'board-tests-team-results'})),
      h('section', {class:'case-work team-inspector', 'aria-label':'团队用例详情'}, h('div', {id:'board-tests-team-case'}))));
}

function VisualCasePanel({hidden}: {hidden: boolean}) {
  return h('section', {id:'board-tests-visual', class:'case-split', hidden},
    h('aside', {class:'case-side', 'aria-label':'图形用例列表'},
      h('div', {id:'board-tests-visual-management'}),
      h('div', {id:'board-tests-visual-list'}),
      h('div', {id:'board-tests-visual-history-host'})),
    h('section', {class:'case-work', 'aria-label':'图形用例详情'},
      h('div', {id:'board-tests-visual-launch'}),
      h('div', {id:'board-tests-visual-editor-host'}),
      h('div', {id:'board-tests-visual-feedback'}),
      h('div', {id:'board-tests-visual-details'}),
      h('ul', {id:'board-tests-visual-results', class:'case-outcomes'})));
}

export function CaseLibrary({source, board, scoped, select, openTitanX, close, station, results, openResults, openStation}: LibraryProps) {
  // Keep every panel mounted so its nested rendering roots survive tab changes.
  return h(Fragment, null,
    h('header', {class:'board-tests-head'},
      h('div', {class:'case-board'}, h('h2', {id:'board-tests-title'}, icon('test-pipe'), station ? '工位用例库' : '用例库'),
        h('span', {id:'board-tests-board',hidden:!!station && (source !== 'visual' || !!results)}, '当前板卡 ', board && h('strong', {'data-i18n-ignore':''}, board.label || board.key),
          board && h('small', {'data-i18n-ignore':''}, 'SN ' + board.serial))),
      h('button', {id:'board-tests-close', type:'button', class:'icon-button', 'aria-label':'关闭', title:'关闭',
        onClick:close}, icon('close'))),
    h('div', {class:'board-tests-body'},
      h('div', {class:'case-toolbar'},
        h('div', {class:'board-tests-sources is-tabs', role:'group', 'aria-label':'用例来源'},
          librarySources.filter(({id}) => station ? id !== 'visual' || source === 'visual' && !results : id !== 'serial').map(({id, label, icon:name}) =>
            h('button', {key:id, id:'board-tests-' + id + '-tab',
              type:'button', 'aria-pressed':!results && source === id, 'aria-controls':'board-tests-' + (id === 'serial' ? 'local' : id),
              onClick:() => select(id)}, icon(name), station && id === 'local' ? '本地板卡用例' : station && id === 'visual' ? 'DeckLab 运行' : label)),
          station && h('button',{type:'button',id:'board-tests-batch-tab','aria-pressed':!!results,disabled:!openResults,
            'aria-controls':'board-tests-batch',onClick:openResults},icon('list-check'),'本次运行')),
        openStation && source === 'team' && h('button',{type:'button',id:'team-open-station',onClick:openStation},'多板运行'),
        h('button', {id:'titanx-setup-open', type:'button', hidden:scoped || source !== 'team', onClick:openTitanX},
          icon('settings'), '工位接入')),
      h(LocalCasePanel, {hidden:(source !== 'local' && source !== 'serial') || !!results}),
      h(TeamCasePanel, {hidden:source !== 'team' || !!results}),
      h('section', {id:'board-tests-batch', hidden:!results, class:'case-split'},
        h('aside', {class:'case-side', id:'team-batch-boards'}),
        h('section', {class:'case-work'},
          h('div',{id:'team-batch-result'}), h('div',{id:'team-batch-logs'}),
          h('div',{id:'batch-tests-local',class:'board-tests-detail',hidden:true},
            h('div',{class:'board-tests-rounds'},h('div',{id:'batch-tests-jump'}),
              h('ul',{id:'batch-tests-rounds','aria-label':'轮次结果'})),
            h('section',{id:'batch-tests-inspector',class:'board-tests-inspector','aria-labelledby':'batch-tests-log-title'})))),
      h(VisualCasePanel, {hidden:source !== 'visual' || !!results})),
    h('section', {id:'team-author', hidden:true, 'aria-labelledby':'team-author-title'}));
}
