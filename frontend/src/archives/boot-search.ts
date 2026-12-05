// Startup-log search owns its filters, page cursor and pending requests.
namespace deckLabBootSearch {
  export interface BootLog {
    id: string;
    number: number;
    started?: string;
    dates?: string[];
    date?: string;
    marker?: string;
    alias?: string;
    file?: string;
    file_off?: number;
  }
  interface BootMatch extends BootLog {excerpt?: string; at?: string}
  interface BootSearchState<Context> {
    ctx: Context;
    query: string;
    since: string;
    until: string;
    recent: boolean;
    controller: AbortController;
    offset: number;
    pageSeq: number;
    page?: {results: BootMatch[]; more: boolean} | null;
    countState: '' | 'pending' | 'failed' | 'done';
    total: number | null;
    anchor?: {file: string; file_off: number};
    error?: string;
  }
  interface BootSearchReply {
    error?: string;
    results?: BootMatch[];
    bounds?: {since: string; until: string};
    total?: number;
    more?: boolean;
  }
  interface Scope {key: string; serial?: string}
  interface Options<Context> {
    input(id: 'boot-search-since' | 'boot-search-until' | 'boot-search-page'): HTMLInputElement;
    fetch: typeof window.fetch;
    isCurrent(ctx: Context | null): ctx is Context;
    getView(): Context | null;
    connectionQuery(ctx: Context): string;
    logsVisible(): boolean;
    openLogs(): void;
    setSearchDraft(query: string): void;
    openMatch(ctx: Context | null, match: BootLog, query: string): void;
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

  export function mount<Context extends Scope>(bootPanel: HTMLElement, options: Options<Context>) {
    const {h, render, Fragment} = window.preact;
    const $ = options.input;
    const bootPageSize = 20;
    let bootSearch: BootSearchState<Context> | null = null;
    const bootDraft = {since:'', until:'', page:'1'};
    // Replace markup from older installed Web components when mounting.
    bootPanel.textContent = '';

    function clearBootSearch() {
      bootSearch?.controller.abort();
      bootSearch = null;
      Object.assign(bootDraft, {since:'', until:'', page:'1'});
      paintBootSearch();
    }

    function timeInput(date: Date) {
      return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
    }

    function searchBootLogs(query: string) {
      const useDefault = !bootSearch || (bootSearch.recent && bootSearch.since === bootDraft.since
        && bootSearch.until === bootDraft.until);
      submitBootSearch(query, useDefault);
    }

    function searchAllBootLogs(query: string) {
      if (bootSearch?.query === query && !bootSearch.since && !bootSearch.until
          && !bootSearch.error && activeBootSearch(bootSearch)) {
        if (!options.logsVisible()) options.openLogs();
        return;
      }
      bootDraft.since = bootDraft.until = '';
      submitBootSearch(query);
    }

    function submitBootSearch(query: string, recent = false) {
      const ctx = options.getView();
      if (!options.isCurrent(ctx)) return;
      if (recent) {
        const now = new Date();
        bootDraft.since = timeInput(new Date(now.getTime() - 86400000));
        bootDraft.until = timeInput(now);
      }
      bootDraft.page = '1';
      bootSearch?.controller.abort();
      bootSearch = {ctx, query, since:bootDraft.since, until:bootDraft.until, recent,
        pageSeq:0, offset:0, total:null, countState:'', controller:new AbortController()};
      options.openLogs();
      if (query) loadBootSearchPage(0);
      else paintBootSearch();
    }

    function activeBootSearch(search: BootSearchState<Context>) {
      const view = options.getView(), ctx = search.ctx;
      return search === bootSearch && view && view.key === ctx.key && (view.serial || '') === (ctx.serial || '')
        && options.connectionQuery(view) === options.connectionQuery(ctx);
    }

    async function requestBootSearch(search: BootSearchState<Context>, offset: number, limit: number, count = false) {
      const ctx = search.ctx;
      const params = new URLSearchParams({key:ctx.key, serial:ctx.serial || '', q:search.query, offset:String(offset), limit:String(limit)});
      if (search.recent) params.set('recent', '1');
      else {
        if (search.since) params.set('since', search.since);
        if (search.until) params.set('until', search.until);
      }
      if (search.anchor) {
        params.set('anchor_file', search.anchor.file);
        params.set('anchor_off', String(search.anchor.file_off));
      }
      if (count) params.set('count', '1');
      const response = await options.fetch('/api/boot-search?' + params + options.connectionQuery(ctx),
        {cache:'no-store', signal:search.controller.signal});
      const data: BootSearchReply = await response.json();
      if (data.error) throw new Error(data.error);
      return data;
    }

    function bootSearchSummary(search: BootSearchState<Context> | null) {
      if (!search?.query) return '输入关键词搜索启动日志';
      if (search.error) return '搜索失败：' + search.error;
      if (!search.page) return '正在搜索当前设备的全部启动日志…';
      const {offset, total, countState} = search;
      const count = search.page.results.length, page = offset / bootPageSize + 1;
      const lastPage = total === null ? null : Math.ceil(total / bootPageSize);
      const detail = lastPage !== null ? ' / ' + total
        : countState === 'failed' ? ' · 总页数暂不可用' : ' · 正在统计总页数…';
      if (!count) {
        if (!offset && !total) return '无匹配 · 共 0 页';
        return '本页无匹配' + (lastPage === null ? detail : ' · 共 ' + lastPage + ' 页');
      }
      return '页码 ' + page + (lastPage !== null ? ' / ' + lastPage : '')
        + ' · 结果 ' + (offset + 1) + '–' + (offset + count) + detail;
    }

    function paintBootSearch() {
      const search = bootSearch;
      const offset = search?.offset || 0, page = search?.page;
      const loading = !!search?.query && !page && !search?.error;
      const lastPage = search?.total == null ? undefined : Math.max(1, Math.ceil(search.total / bootPageSize));
      const currentPage = search?.pageSeq;
      const query = search?.query || '';
      bootPanel.hidden = !search;
      render(h(Fragment, null,
        h('div', {className:'boot-search-heading'},
          h('strong', null, '搜索结果'), h('button', {id:'boot-search-close', type:'button', onClick:clearBootSearch}, '关闭搜索')),
        h('form', {id:'boot-search-filter', className:'boot-search-filter', 'aria-label':'按采集时间筛选',
          onSubmit:(event: SubmitEvent) => {
            event.preventDefault();
            bootDraft.since = $('boot-search-since').value;
            bootDraft.until = $('boot-search-until').value;
            submitBootSearch(query);
          }},
          h('div', {className:'boot-search-times'},
            h('label', null, '开始时间', h('input', {id:'boot-search-since', type:'datetime-local', step:1, value:bootDraft.since,
              onInput:event => { bootDraft.since = event.currentTarget.value; }})),
            h('label', null, '结束时间', h('input', {id:'boot-search-until', type:'datetime-local', step:1, value:bootDraft.until,
              onInput:event => { bootDraft.until = event.currentTarget.value; }}))),
          h('div', {className:'boot-search-actions'},
            h('small', null, '采集器本地时间'), h('button', {type:'submit'}, '应用时间'),
            h('button', {id:'boot-search-reset-time', type:'button', onClick:() => {
              bootDraft.since = bootDraft.until = '';
              submitBootSearch(query);
            }}, '不限时间'))),
        h('div', {id:'boot-search-summary', role:'status'}, bootSearchSummary(search)),
        h('form', {id:'boot-search-pager', className:'boot-search-actions boot-search-pager',
          'aria-label':'启动日志搜索分页', hidden:!offset && !page?.more, onSubmit:(event: SubmitEvent) => {
            event.preventDefault();
            const page = Number($('boot-search-page').value), target = (page - 1) * bootPageSize;
            if (search?.query && Number.isSafeInteger(page) && Number.isSafeInteger(target) && target >= 0) {
              loadBootSearchPage(target);
            }
          }},
          h('button', {id:'boot-search-prev', type:'button', disabled:loading || !offset,
            onClick:() => loadBootSearchPage(Math.max(0, offset - bootPageSize))}, '上一页'),
          h('button', {id:'boot-search-next', type:'button', disabled:loading || !page?.more,
            onClick:() => loadBootSearchPage(offset + bootPageSize)}, '下一页'),
          h('label', null, '页码 ', h('input', {id:'boot-search-page', type:'number', min:1, max:lastPage, step:1,
            required:true, value:bootDraft.page, onInput:event => { bootDraft.page = event.currentTarget.value; }})),
          h('button', {type:'submit'}, '跳转')),
        h('div', {id:'boot-search-matches', 'aria-busy':loading},
          search && page && h(BootMatches, {matches:page.results, query:search.query, open:match => {
            if (!activeBootSearch(search) || search.pageSeq !== currentPage) return;
            options.openMatch(options.getView(), match, search.query);
            options.setSearchDraft(search.query);
          }}))), bootPanel);
    }

    function redirectToLastBootPage(search: BootSearchState<Context>, matches: BootMatch[]) {
      const {offset,total} = search;
      if (!matches.length && offset && total !== null && offset >= total) {
        void loadBootSearchPage(Math.max(0, Math.ceil(total / bootPageSize) - 1) * bootPageSize);
        return true;
      }
      return false;
    }

    async function countBootSearch(search: BootSearchState<Context>) {
      search.countState = 'pending';
      try {
        const data = await requestBootSearch(search, 0, 1, true);
        if (!activeBootSearch(search) || search.total !== null) return;
        if (typeof data.total !== 'number' || !Number.isSafeInteger(data.total)) throw new Error('missing archive match count');
        search.total = data.total;
        search.countState = 'done';
      } catch (_) {
        if (!activeBootSearch(search)) return;
        search.countState = 'failed';
      }
      if (search.page && redirectToLastBootPage(search, search.page.results)) return;
      paintBootSearch();
    }

    async function loadBootSearchPage(offset: number) {
      const search = bootSearch;
      if (!search || !activeBootSearch(search)) return;
      const seq = ++search.pageSeq;
      search.offset = offset;
      search.page = null;
      search.error = '';
      bootDraft.page = String(offset / bootPageSize + 1);
      paintBootSearch();
      const isCurrentPage = () => activeBootSearch(search) && search.pageSeq === seq;
      try {
        const data = await requestBootSearch(search, offset, bootPageSize);
        if (!isCurrentPage()) return;
        if (data.bounds && search.recent) {
          if (bootDraft.since === search.since) bootDraft.since = data.bounds.since;
          if (bootDraft.until === search.until) bootDraft.until = data.bounds.until;
          search.since = data.bounds.since;
          search.until = data.bounds.until;
          search.recent = false;
        }
        const matches = data.results || [];
        const newest = matches[0];
        if (!offset && !search.anchor && newest?.file && typeof newest.file_off === 'number' && Number.isSafeInteger(newest.file_off)) {
          search.anchor = {file: newest.file, file_off: newest.file_off};
        }
        if (typeof data.total === 'number' && Number.isSafeInteger(data.total)) search.total = data.total;
        if (redirectToLastBootPage(search, matches)) return;
        search.page = {results:matches, more:!!data.more};
        paintBootSearch();
        if (data.more && search.total === null && !search.countState) countBootSearch(search);
      } catch (error) {
        if (!isCurrentPage()) return;
        search.error = error instanceof Error ? error.message : String(error);
        paintBootSearch();
      }
    }

    paintBootSearch();
    return {search: searchBootLogs, searchAll: searchAllBootLogs, clear: clearBootSearch};
  }
}
