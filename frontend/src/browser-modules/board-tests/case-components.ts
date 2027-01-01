import type {PlanImage} from './case-plan-model';

const {h, Fragment} = window.preact;

export function imageReceipt(image:PlanImage) {
  return h('details',{class:'plan-image-receipt'},h('summary',null,'刷机记录'),
    h('small',null,'刷机任务 ',image.task_id),
    image.system_disk && h('small',null,'写入目标 ',image.system_disk),
    h('small',null,'系统 SHA-256 ',image.sha256),
    image.firmware_sha256 && h('small',null,'固件 SHA-256 ',image.firmware_sha256));
}

export function icon(name: string) {
  return h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name}));
}

export interface CaseStep {command?: string; expected?: string}

interface StepsProps {
  items: CaseStep[];
  id?: string;
  shell?: boolean;
  visual?: boolean;
}

// Keep each pair together when the inspector is too narrow for two columns.
// Older definitions can contain paragraphs or numbered prose in a single step.
export function Steps({items, id, shell, visual}: StepsProps) {
  if (!items.length) return h('p', {class:'case-empty'}, '该用例尚未填写步骤。');
  const action = shell ? '执行命令' : '执行步骤';
  return h('div', {class:'case-steps'},
    h('div', {class:'case-steps-heading', 'aria-hidden':'true'},
      h('span', null, action), h('span', null, '预期结果')),
    h('ol', {id, 'aria-label':action + '与预期结果'}, items.map(({command, expected}, index) =>
      h('li', {key:index},
        h('span', {class:'case-step-number', 'aria-hidden':'true'}, index + 1),
        h('div', {class:'case-step-command'},
          h('strong', {class:'case-step-label'}, action),
          h(shell ? 'pre' : 'div', {id:visual && !index ? 'board-tests-visual-steps' : undefined,
            'data-i18n-ignore':command ? '' : undefined}, command || '未填写操作')),
        h('div', {class:'case-step-result'},
          h('strong', {class:'case-step-label'}, '预期结果'),
          h('div', {id:visual && !index ? 'board-tests-visual-assertion' : undefined,
            'data-i18n-ignore':!shell && expected ? '' : undefined}, shell
            ? h(Fragment, null, expected ? '退出码为 0，串口输出包含' : '退出码为 0',
              expected && h('code', {'data-i18n-ignore':''}, expected))
            : expected || h('span', {class:'case-muted'}, '未填写预期结果')))))));
}

export interface Choice {id: string; title: string; note: string; kind: string}

// Scroll just the catalogue. Scrolling the dialog would move the definition
// or pull a narrow screen away from its compact selector.
export function revealChoice(host: HTMLElement) {
  const list = host.querySelector<HTMLElement>('.case-list');
  const row = list?.querySelector<HTMLElement>('[aria-current=true]');
  if (!list || !row || !list.clientHeight) return;
  const bounds = list.getBoundingClientRect();
  const {top, bottom} = row.getBoundingClientRect();
  if (top < bounds.top) list.scrollTop += top - bounds.top;
  else if (bottom > bounds.bottom) list.scrollTop += bottom - bounds.bottom;
}

interface ChoiceListProps {
  id: string;
  label: string;
  items: Choice[];
  selected?: string;
  count?: number;
  disabled?: boolean;
  filter: string;
  query(text: string): void;
  choose(id: string): void;
}

export function ChoiceList({id, label, items, count, selected, disabled, filter, query, choose}: ChoiceListProps) {
  const term = filter.trim().toLowerCase();
  const visible = term ? items.filter(row => [row.title, row.kind, row.note, row.id].join(' ').toLowerCase().includes(term)) : items;
  return h('div', {class:'case-choices'},
    h('label', {class:'case-filter'}, icon('search'),
      h('input', {type:'search', 'aria-label':'搜索' + label, placeholder:'搜索' + label, value:filter,
        'aria-controls':id, onInput:event => query(event.currentTarget.value)})),
    h('p', {class:'case-count', role:'status'}, term ? '找到 ' + visible.length + ' 项'
      : h(Fragment, null, label, ' · ', count ?? items.length)),
    h('ul', {id, class:'case-list', 'aria-label':label}, visible.map(row =>
      h('li', {key:row.id}, h('button', {type:'button', disabled,
        'aria-current':row.id === selected ? 'true' : undefined, onClick:() => choose(row.id)},
        h('strong', {'data-i18n-ignore':row.id ? '' : undefined}, row.title),
        h('small', null, h('span', {class:'case-kind'}, row.kind), row.note))))),
    term && (!visible.length || selected !== undefined && !visible.some(row => row.id === selected)) && h('div', {class:'case-filter-notice'},
      h('span', null, visible.length ? '已选用例不在搜索结果中。' : '没有匹配的用例。'),
      h('button', {class:'case-clear-filter', type:'button', onClick:() => query('')}, '清除搜索')));
}
