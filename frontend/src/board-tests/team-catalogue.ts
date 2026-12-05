namespace DeckLabTeamCatalogue {
  const {h, Fragment} = window.preact;

  export interface Entry {
    id: number;
    name: string;
    code?: string;
    automated?: boolean;
    review_status?: number | null;
    order?: number;
    times?: number;
  }

  export const reviewStates = ['待评审', '评审中', '已评审', '评审未通过'];

  interface SearchProps {
    group: string;
    groups: Entry[];
    draft: string;
    changeGroup(group: string): void;
    changeDraft(query: string): void;
    search(query: string): void;
  }

  export function Search({group, groups, draft, changeGroup, changeDraft, search}: SearchProps) {
    return h('form', {id:'board-tests-team-search', class:'team-search',
      onSubmit:(event: import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
        event.preventDefault();
        search(String(new FormData(event.currentTarget).get('name') || ''));
      }},
    h('label', {class:'ft-field'}, '用例组', h('select', {id:'board-tests-team-group', value:group,
      onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => changeGroup(event.currentTarget.value)},
      h('option', {value:''}, '全部用例'),
      groups.map(entry => h('option', {key:entry.id, value:String(entry.id)}, entry.name)))),
    h('label', {class:'ft-field'}, '用例名称',
      h('input', {id:'board-tests-team-name', name:'name', type:'search', value:draft, maxLength:200,
        placeholder:'输入用例名称', onInput:event => changeDraft(event.currentTarget.value)})),
    h('button', {type:'submit'}, '搜索'));
  }

  interface ResultsProps {
    group: string;
    page: number;
    pages: number;
    items: Entry[];
    picked: number | null;
    busy: boolean;
    status: string;
    select(id: number): void;
    loadPage(page: number): void;
  }

  export function Results({group, page, pages, items, picked, busy, status, select, loadPage}: ResultsProps) {
    return h(Fragment, null,
      h('p', {id:'board-tests-team-status', role:'status'}, status),
      h('ul', {id:'board-tests-team-list', class:'board-tests-team-list', 'aria-busy':busy}, items.map(item => {
        const subtitle = group ? item.code + ' · 顺序 ' + item.order + ' · ' + item.times + ' 次'
          : [item.code, item.automated ? '已自动化' : '待自动化',
            reviewStates[item.review_status ?? -1] || '评审状态未知'].filter(Boolean).join(' · ');
        return h('li', {key:item.id}, h('button', {type:'button',
          'aria-current':picked === item.id ? 'true' : undefined, onClick:() => select(item.id)},
          h('strong', {'data-i18n-ignore':''}, item.name), h('small', null, subtitle)));
      })),
      h('div', {class:'team-pagination'},
        h('button', {id:'board-tests-team-prev', type:'button', disabled:busy || page <= 1 || !pages,
          onClick:() => loadPage(page - 1)}, '上一页'),
        h('button', {id:'board-tests-team-next', type:'button', disabled:busy || page >= pages,
          onClick:() => loadPage(page + 1)}, '下一页')));
  }
}
