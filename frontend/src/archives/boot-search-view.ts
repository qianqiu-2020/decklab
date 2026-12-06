// Search controls render a snapshot and emit actions. The controller owns requests and drafts.
namespace deckLabBootSearch {
  export interface BootMatch extends BootLog {excerpt?: string; at?: string}
  export interface TimeRange {since: string; until: string}
  interface Draft extends TimeRange {page: string}
  interface SearchPanelProps {
    draft: Readonly<Draft>;
    summary: string;
    query: string;
    matches: BootMatch[];
    loading: boolean;
    offset: number;
    more: boolean;
    lastPage?: number;
    close(): void;
    resetTime(): void;
    editDraft(change: Partial<Draft>): void;
    applyTime(range: TimeRange): void;
    previousPage(): void;
    nextPage(): void;
    jump(page: string): void;
    openMatch(match: BootLog): void;
  }

  function BootMatches({matches, query, open}: {matches: BootMatch[]; query: string; open: (match: BootMatch) => void}) {
    const {h, Fragment} = window.preact;
    return h(Fragment, null, matches.map((match, index) => {
      let text = match.excerpt || '';
      if (match.at && text.startsWith(match.at + '  ')) {
        const body = text.slice(match.at.length + 2);
        if (body.toLowerCase().includes(query.toLowerCase())) text = body;
      }
      return h('button', {key: index, type: 'button', className: 'boot-search-match', onClick: () => open(match)},
        h('span', {ref: (excerpt: HTMLSpanElement | null) => {
          if (excerpt) {
            excerpt.textContent = '';
            window.DeckLabShellHighlight.render(excerpt, text, query);
          }
        }}));
    }));
  }

  export function SearchPanel({
    draft, summary, query, matches, loading, offset, more, lastPage,
    close, resetTime, editDraft, applyTime, previousPage, nextPage, jump, openMatch,
  }: SearchPanelProps) {
    const {h, Fragment, createRef} = window.preact;
    const since = createRef<HTMLInputElement>(), until = createRef<HTMLInputElement>();
    const page = createRef<HTMLInputElement>();
    return h(Fragment, null,
      h('div', {className:'boot-search-heading'},
        h('strong', null, '搜索结果'), h('button', {id:'boot-search-close', type:'button', onClick:close}, '关闭搜索')),
      h('form', {id:'boot-search-filter', className:'boot-search-filter', 'aria-label':'按采集时间筛选',
        onSubmit:(event: SubmitEvent) => {
          event.preventDefault();
          if (since.current && until.current) applyTime({since:since.current.value, until:until.current.value});
        }},
        h('div', {className:'boot-search-times'},
          h('label', null, '开始时间', h('input', {id:'boot-search-since', ref:since, type:'datetime-local', step:1, value:draft.since,
            onInput:event => editDraft({since:event.currentTarget.value})})),
          h('label', null, '结束时间', h('input', {id:'boot-search-until', ref:until, type:'datetime-local', step:1, value:draft.until,
            onInput:event => editDraft({until:event.currentTarget.value})}))),
        h('div', {className:'boot-search-actions'},
          h('small', null, '采集器本地时间'), h('button', {type:'submit'}, '应用时间'),
          h('button', {id:'boot-search-reset-time', type:'button', onClick:resetTime}, '不限时间'))),
      h('div', {id:'boot-search-summary', role:'status'}, summary),
      h('form', {id:'boot-search-pager', className:'boot-search-actions boot-search-pager',
        'aria-label':'启动日志搜索分页', hidden:!offset && !more,
        onSubmit:(event: SubmitEvent) => { event.preventDefault(); if (page.current) jump(page.current.value); }},
        h('button', {id:'boot-search-prev', type:'button', disabled:loading || !offset, onClick:previousPage}, '上一页'),
        h('button', {id:'boot-search-next', type:'button', disabled:loading || !more, onClick:nextPage}, '下一页'),
        h('label', null, '页码 ', h('input', {id:'boot-search-page', ref:page, type:'number', min:1, max:lastPage, step:1,
          required:true, value:draft.page, onInput:event => editDraft({page:event.currentTarget.value})})),
        h('button', {type:'submit'}, '跳转')),
      h('div', {id:'boot-search-matches', 'aria-busy':loading},
        h(BootMatches, {matches, query, open:openMatch})));
  }
}
