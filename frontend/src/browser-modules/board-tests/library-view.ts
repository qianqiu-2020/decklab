import {icon} from './case-components';

const {h, Fragment} = window.preact;

export type LibrarySource = 'team' | 'local' | 'serial' | 'visual';
export type RecordPage = '' | 'index' | 'batch' | 'receipt' | 'visual' | 'plan' | 'mixed' | 'report';
export interface BoardCaption {key: string; serial: string; label?: string}
interface LibraryProps {
  source: LibrarySource;
  board: BoardCaption | undefined;
  scoped: boolean;
  station: boolean;
  results: RecordPage;
  openResults(): void;
  openPlan?(): void;
  openCatalogue(): void;
  openStation?(): void;
  select(source: LibrarySource): void;
  openTitanX(): void;
  close(): void;
}

export type CaseStart = 'mixed'|'board'|'pc'|'ai'|'team';
export function NewCase({choose,online}:{choose:(value:CaseStart)=>void;online:boolean}) {
  const option = (value:CaseStart,title:string,note:string) => h('button',{
    type:'button',id:'case-start-'+value,onClick:()=>choose(value)},
    icon(value==='mixed'?'switch':value==='ai'?'device-desktop':'terminal'),h('span',null,h('strong',null,title),h('small',null,note)));
  return h(Fragment,null,
    h('h3',{id:'case-start-title'},online ? '新建用例' : '新建本地用例'),
    h('p',null,'先保存到本机，调试无需接入 TitanX。验证后可提交到团队用例库。'),
    h('h4',null,'脚本执行'),
    option('board','板端','在板上运行 Shell 脚本或逐条执行命令。'),
    option('pc','上位机','在工位执行脚本，通过 case-cli 调用串口、ADB 或 SSH。'),
    h('h4',null,'AI 按步骤执行'),
    option('ai','远程桌面','AI 在工位按步骤操作板卡桌面，核对预期结果。运行需要配置模型。'),
    h('h4',null,'脚本与 AI 混合执行'),
    option('mixed','混合用例','按顺序组合已保存的脚本和 AI 桌面步骤。在本机调试和执行，可加入测试计划。'),
    h('div',{class:'case-new-actions'},
      online && h('button',{type:'button',id:'case-start-team',onClick:()=>choose('team')},'直接在 TitanX 创建'),
      h('button',{type:'button',onClick:(event:import('preact').TargetedMouseEvent<HTMLButtonElement>)=>event.currentTarget.closest('dialog')?.close()},'取消')));
}

// The left column chooses a definition. A serial console is an execution
// route for a saved Shell case, not a separate copy of that case.
function Catalogue({source, station, results, select,board,openPlan}: LibraryProps) {
  const visual = source === 'visual';
  const local = source === 'local' || source === 'serial';
  const reviewing = results === 'visual';
  const assigned = station && visual && !!board?.serial;
  return h('div', {class:source === 'team' ? 'case-split case-team-split' : 'case-split', id:'case-catalogue', hidden:!!results && !reviewing},
    h('aside', {class:'case-side', 'aria-label':'用例列表'},
      h('div',{class:'case-origin', role:'group', 'aria-label':'收录状态', hidden:reviewing},
        h('button',{id:'board-tests-team-tab',type:'button','aria-controls':'board-tests-team','aria-pressed':source === 'team',
          onClick:() => select('team')},'TitanX 已收录'),
        h('button',{id:'board-tests-local-tab',type:'button','aria-controls':'board-tests-local','aria-pressed':local || visual && !assigned,
          onClick:() => select('local')},'本地调试')),
      h('div',{class:'case-types',role:'group','aria-label':'用例类型',hidden:reviewing || station && !openPlan && !visual || source === 'team'},
        !assigned && h('button',{type:'button','aria-pressed':local,onClick:() => select('local')},icon('terminal'),'脚本、混合与内置'),
        h('button',{id:'board-tests-visual-tab',type:'button','aria-controls':'board-tests-visual','aria-pressed':visual,onClick:() => select('visual')},
          icon('device-desktop'),assigned ? 'DeckLab 运行' : 'AI 按步骤执行')),
      h('div',{class:'case-catalogue-list',hidden:source!=='team'},
        h('div',{id:'board-tests-team-create'}),
        h('div',{id:'board-tests-team-controls'}),
        h('div',{id:'board-tests-team-results'})),
      h('div',{id:'board-tests-local-list',class:'case-catalogue-list',hidden:!local}),
      h('div',{class:'case-catalogue-list',hidden:!visual},
        h('div',{id:'board-tests-visual-management'}),
        h('div',{id:'board-tests-visual-list'}),
        h('div',{id:'board-tests-visual-history-host'}))),
    h('section', {id:'board-tests-local', class:'case-work', 'aria-label':'本地用例详情', hidden:!local},
      h('div', {id:'board-tests-local-controls'}),
      h('section', {id:'board-tests-definition', class:'board-tests-definition', hidden:true,
        'aria-labelledby':'board-tests-definition-title'})),
    h('section', {id:'board-tests-team',class:'case-work team-inspector', 'aria-label':'团队用例详情',hidden:source!=='team'},
      h('div', {id:'board-tests-team-case'})),
    h('section', {id:'board-tests-visual',class:'case-work', 'aria-label':'图形用例详情', hidden:!visual},
      h('div', {id:'board-tests-visual-launch'}),
      h('div', {id:'board-tests-visual-editor-host'}),
      h('div', {id:'board-tests-visual-feedback'}),
      h('div', {id:'board-tests-visual-details'}),
      h('ul', {id:'board-tests-visual-results', class:'case-outcomes'})));
}

function ExecutionHistory({results}: LibraryProps) {
  return h(Fragment,null,
    h('section',{id:'case-records',class:'case-split',hidden:results!=='index','aria-label':'执行记录'},
      h('aside',{class:'case-side',id:'case-record-list'}),
      h('section',{class:'case-work',id:'case-record-work'},
        h('div',{id:'case-record-detail'}), h('div',{id:'case-record-logs'}))),
    h('section',{id:'case-receipt',class:'case-work',hidden:results!=='receipt'},
      h('div',{id:'board-tests-receipt-actions'}),
      h('section', {id:'board-tests-runs', class:'board-tests-runs', hidden:true, 'aria-label':'执行详情'},
        h('div', {id:'board-tests-local-history'}),
        h('div', {id:'board-tests-result'}),
        h('div', {id:'board-tests-personal-logs'}),
        h('div', {class:'board-tests-detail'},
          h('div', {class:'board-tests-rounds'},
            h('div', {id:'board-tests-local-jump'}),
            h('ul', {id:'board-tests-rounds', 'aria-label':'轮次结果'})),
          h('section', {id:'board-tests-inspector', class:'board-tests-inspector',
            'aria-labelledby':'board-tests-log-title'})))),
    h('section', {id:'board-tests-batch', hidden:results!=='batch', class:'case-split'},
      h('aside', {class:'case-side', id:'team-batch-boards'}),
      h('section', {class:'case-work'},
        h('div',{id:'team-batch-result'}), h('div',{id:'team-batch-logs'}),
        h('div',{id:'batch-tests-local',class:'board-tests-detail',hidden:true},
          h('div',{class:'board-tests-rounds'},h('div',{id:'batch-tests-jump'}),
            h('ul',{id:'batch-tests-rounds','aria-label':'轮次结果'})),
          h('section',{id:'batch-tests-inspector',class:'board-tests-inspector','aria-labelledby':'batch-tests-log-title'})))));
}

export function CaseLibrary(props: LibraryProps) {
  const {source, board, scoped, openTitanX, close, station, results, openResults, openCatalogue, openStation} = props;
  // Keep every panel mounted so its nested rendering roots survive tab changes.
  return h(Fragment, null,
    h('dialog',{id:'case-start',class:'case-new-dialog','aria-labelledby':'case-start-title'}),
    h('header', {class:'board-tests-head'},
      h('div', {class:'case-board'}, h('h2', {id:'board-tests-title'}, icon('test-pipe'), station ? '工位用例库' : '用例库'),
        h('span', {id:'board-tests-board',hidden:station && (!board?.serial || source !== 'visual' || !!results && results!=='visual')}, '当前板卡 ', board && h('strong', {'data-i18n-ignore':''}, board.label || board.key),
          board && h('small', {'data-i18n-ignore':''}, 'SN ' + board.serial))),
      h('button', {id:'board-tests-close', type:'button', class:'icon-button', 'aria-label':'关闭', title:'关闭',
        onClick:close}, icon('close'))),
    h('div', {class:'board-tests-body'},
      h('div', {class:'case-toolbar'},
        h('div', {class:'board-tests-sources is-tabs', role:'group', 'aria-label':'用例库'},
          h('button',{id:'board-tests-catalogue-tab',type:'button','aria-pressed':!results || results==='mixed',
            'aria-controls':results==='mixed'?'case-plan-editor':'case-catalogue',onClick:openCatalogue},icon('list-check'),'用例'),
          props.openPlan && h('button',{type:'button',id:'case-plan-tab','aria-pressed':results==='plan',
            'aria-controls':'case-plan-editor',onClick:props.openPlan},icon('switch'),'测试计划'),
          h('button',{type:'button',id:station ? 'board-tests-batch-tab' : 'board-tests-show-runs','aria-pressed':!!results && results!=='plan' && results!=='mixed',
            'aria-controls':'case-records',onClick:openResults},icon('log'),'执行记录')),
        !!results && results !== 'index' && results !== 'plan' && results !== 'mixed' && h('button',{type:'button',id:'case-return-records',onClick:openResults},'返回记录列表'),
        openStation && !results && source === 'team' && h('button',{type:'button',id:'team-open-station',onClick:openStation},'多板运行'),
        h('button', {id:'titanx-setup-open', type:'button', hidden:scoped || !!results || source!=='team', onClick:openTitanX},
          icon('settings'), '工位接入')),
      h(Catalogue,props),
      h('section',{class:'case-split',id:'case-plan-editor',hidden:results!=='plan' && results!=='mixed','aria-label':results==='mixed'?'混合用例':'测试计划'}),
      h('section',{class:'case-split',id:'case-plan-report',hidden:results!=='report','aria-label':'计划执行详情'}),
      h(ExecutionHistory,props)),
    h('section', {id:'team-author', hidden:true, 'aria-labelledby':'team-author-title'}));
}
