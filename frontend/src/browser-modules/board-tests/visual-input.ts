import type {TargetedEvent} from 'preact';

const {h} = window.preact;

const inputs = [
  ['click_desktop', '鼠标点击'],
  ['press_desktop_key', '键盘按键'],
  ['drag_desktop', '鼠标拖动'],
  ['scroll_desktop', '滚轮'],
  ['type_desktop_text', '输入文本'],
] as const;
const policies = [
  ['observe', '仅观察画面'],
  ['limited', '按类型限次'],
  ['interact', '允许全部桌面输入'],
] as const;
type Tool = typeof inputs[number][0];
type Policy = typeof policies[number][0];

export interface VisualInputPolicy {
  desktop?: 'observe' | 'interact';
  input_limits?: Partial<Record<Tool, number>> | null;
}
export interface InputDraft {
  policy: Policy;
  counts: Partial<Record<Tool, string>>;
}

function access(entry: VisualInputPolicy): Policy {
  if (entry.desktop === 'observe') return 'observe';
  return entry.input_limits ? 'limited' : 'interact';
}

export function inputDraft(entry?: VisualInputPolicy): InputDraft {
  return {
    policy:entry ? access(entry) : 'observe',
    counts:Object.fromEntries(inputs.flatMap(([key]) => {
      const limit = entry?.input_limits?.[key];
      return limit === undefined ? [] : [[key, String(limit)]];
    })),
  };
}

export function inputPolicy(draft: InputDraft): VisualInputPolicy {
  if (draft.policy !== 'limited') return {desktop:draft.policy, input_limits:null};
  const limits: NonNullable<VisualInputPolicy['input_limits']> = {};
  for (const [key] of inputs) {
    const count = draft.counts[key]?.trim();
    if (!count) continue;
    const value = Number(count);
    if (!Number.isInteger(value) || value < 1 || value > 20) throw new Error('每项输入次数须为 1 至 20 的整数。');
    limits[key] = value;
  }
  if (!Object.keys(limits).length) throw new Error('请为至少一项输入设置次数，或选择仅观察画面。');
  return {desktop:'interact', input_limits:limits};
}

export function InputEditor({draft, disabled, changePolicy}: {
  draft: InputDraft; disabled: boolean; changePolicy(policy: Policy): void;
}) {
  return h('fieldset', {class:'visual-input-policy', disabled},
    h('legend', null, '桌面权限'),
    h('select', {name:'desktop_policy', 'aria-label':'桌面权限', value:draft.policy,
      onChange:(event: TargetedEvent<HTMLSelectElement>) => {
        const selected = policies.find(([key]) => key === event.currentTarget.value);
        if (selected) changePolicy(selected[0]);
      }}, policies.map(([key, label]) => h('option', {key, value:key}, label))),
    draft.policy === 'limited' && h('p', {class:'visual-input-hint'}, '仅向执行器提供设置了次数的操作。每项 1 至 20 次。'),
    draft.policy === 'limited' && h('div', {class:'visual-input-counts'}, inputs.map(([key, label]) =>
      h('label', {class:'ft-field', key}, label, h('input', {type:'number', name:key, min:1, max:20, step:1,
        value:draft.counts[key] || '',
        onInput:(event: TargetedEvent<HTMLInputElement>) => { draft.counts[key] = event.currentTarget.value; }})))));
}

export function InputSummary({entry}: {entry: VisualInputPolicy}) {
  const t = window.DeckLabI18n.translate;
  const policy = access(entry);
  const label = policies.find(([key]) => key === policy)?.[1] || '';
  const counts = policy === 'limited' ? inputs.flatMap(([key, name]) => {
    const limit = entry.input_limits?.[key];
    return limit ? [t(name) + ' × ' + limit] : [];
  }) : [];
  return h('p', {id:'board-tests-visual-input-policy'}, [t(label), ...counts].join(' · '));
}
