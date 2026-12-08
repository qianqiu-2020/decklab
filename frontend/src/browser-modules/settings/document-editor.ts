import type {JSONObject} from './transfer';
import type {TargetedEvent} from 'preact';

const {Component, h} = window.preact;
type Value = JSONObject[string];
type Collection = JSONObject | Value[];
type Edit = (value: Value) => void;
const types = [
  ['文本', ''], ['数字', 0], ['开关', false], ['分组', {}], ['列表', []], ['空值', null],
] as const;
const fieldLabels: Record<string, string> = {
  profiles:'板卡配置', assignments:'设备分配', default:'默认', boards:'按板卡', ports:'按串口',
  home_assistant:'Home Assistant', slots:'槽位', provider:'提供方', device:'设备', command:'命令',
  timeout:'超时', host:'主机地址', port:'端口', url:'地址', user:'用户名', password:'密码', token:'令牌',
};

function isSecret(key: string, value: Value, secretValues: boolean) {
  return secretValues || /token|password|secret|private_key/i.test(key)
    || (!!value && typeof value === 'object' && !Array.isArray(value) && value.$redacted === true);
}

function Field({field, value, change, secretValues}: {field: string; value: Value; change: Edit; secretValues: boolean}) {
  const label = fieldLabels[field] || field;
  const secret = isSecret(field, value, secretValues);
  if (!secret && value && typeof value === 'object') return h('details', {className:'settings-document-nested'},
    h('summary', null, label, ' · ', Object.keys(value).length),
    h(CollectionFields, {value, onChange:change, secretValues:false}));
  if (typeof value === 'boolean') return h('label', {className:'settings-check'},
    h('input', {type:'checkbox', checked:value, onChange:event => change(event.currentTarget.checked)}), label);
  if (value === null) return h('label', null, label, h('input', {readOnly:true, value:'空值'}));
  const properties = {autocomplete:secret ? 'new-password' : 'off', spellcheck:false,
    value:typeof value === 'string' || typeof value === 'number' ? value : '',
    placeholder:secret && typeof value === 'object' ? '已设置 · 留空保留' : undefined};
  return h('label', null, label,
    !secret && typeof value === 'string' && (value.includes('\n') || field === 'command' || field === 'script')
      ? h('textarea', {...properties, rows:3, onInput:(event: TargetedEvent<HTMLTextAreaElement>) => change(event.currentTarget.value)})
      : h('input', {...properties, type:secret ? 'password' : typeof value === 'number' ? 'number' : 'text',
        step:typeof value === 'number' ? 'any' : undefined, onInput:event => {
          const input = event.currentTarget;
          if (typeof value === 'number') {
            if (Number.isFinite(input.valueAsNumber)) change(input.valueAsNumber);
          } else if (!secret || typeof value !== 'object' || input.value) change(input.value);
        }}));
}

type CollectionProps = {value: Collection; onChange: Edit; secretValues: boolean; hiddenFields?: string[]};
class CollectionFields extends Component<CollectionProps, {field: string; kind: number}> {
  state = {field:'', kind:0};

  render({value, onChange, secretValues, hiddenFields}: CollectionProps, {field, kind}: {field: string; kind: number}) {
    const array = Array.isArray(value);
    const name = field.trim();
    const hidden = (key: string) => key === 'controller_tokens' || !!hiddenFields?.includes(key);
    const add = () => {
      if (!array && (!name || Object.prototype.hasOwnProperty.call(value, name) || hidden(name))) return;
      const initial = structuredClone(types[kind][1]) as Value;
      onChange(array ? [...value, initial] : {...value, [name]:initial});
      this.setState({field:'', kind:0});
    };
    return h('div', {className:'settings-document-rows'},
      Object.entries(value).filter(([key]) => !hidden(key)).map(([key, item]) =>
        h('div', {key, className:'settings-document-row'},
          h(Field, {field:array ? String(Number(key) + 1) : key, value:item, secretValues, change:next => {
            if (array) onChange(value.map((original, index) => index === Number(key) ? next : original));
            else onChange({...value, [key]:next});
          }}),
          h('button', {type:'button', 'aria-label':(fieldLabels[key] || key) + ' · 移除', onClick:() => {
            if (array) onChange(value.filter((_, index) => index !== Number(key)));
            else onChange(Object.fromEntries(Object.entries(value).filter(([name]) => name !== key)));
          }}, '移除'))),
      h('div', {className:'settings-document-add'},
        array ? null : h('label', null, '字段名称', h('input', {value:field, maxLength:128,
          onInput:event => this.setState({field:event.currentTarget.value})})),
        secretValues ? null : h('label', null, '值类型', h('select', {value:String(kind),
          onChange:(event: TargetedEvent<HTMLSelectElement>) => this.setState({kind:Number(event.currentTarget.value)})},
          types.map(([label], i) => h('option', {key:i, value:String(i)}, label)))),
        h('button', {type:'button', disabled:!array && (!name || Object.prototype.hasOwnProperty.call(value, name) || hidden(name)),
          onClick:add}, array ? '添加项目' : '添加字段')));
  }
}

export function DocumentEditor({name, title, source, onChange}: {
  name: string; title: string; source: string; onChange: (value: JSONObject) => void;
}) {
  const value: JSONObject = source ? JSON.parse(source) : {};
  return h('details', {className:'settings-document'}, h('summary', null, title),
    h(CollectionFields, {value, hiddenFields:name === 'profiles' ? ['login_defaults'] : undefined,
      secretValues:name === 'agent_tokens', onChange:next => onChange(next as JSONObject)}));
}
